package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
)

// Migrate brings both databases to the current schema.
func Migrate(ctx context.Context, c *Config) error {
	routes, meta, err := open(ctx, c)
	if err != nil {
		return err
	}
	defer closeAll(routes, meta)
	return migrate(ctx, c, routes, meta)
}

func migrate(ctx context.Context, c *Config, routes *routestore.Store, meta *metastore.Store) error {
	if err := meta.Migrate(ctx); err != nil {
		return err
	}
	return routes.Migrate(ctx, c.Retention)
}

func open(ctx context.Context, c *Config) (*routestore.Store, *metastore.Store, error) {
	meta, err := metastore.Open(ctx, c.Postgres)
	if err != nil {
		return nil, nil, err
	}
	routes, err := routestore.Open(ctx, c.ClickHouse)
	if err != nil {
		meta.Close()
		return nil, nil, err
	}
	return routes, meta, nil
}

func closeAll(routes *routestore.Store, meta *metastore.Store) {
	_ = routes.Close()
	meta.Close()
}

// Run serves the configured roles until the context ends.
func Run(ctx context.Context, c *Config, log *slog.Logger) error {
	routes, meta, err := open(ctx, c)
	if err != nil {
		return err
	}
	defer closeAll(routes, meta)
	if err := migrate(ctx, c, routes, meta); err != nil {
		return err
	}
	box, err := alert.NewBox(c.SecretKey)
	if err != nil {
		return err
	}
	sender, err := alert.NewSender(c.WebhookAllow, c.Kafka)
	if err != nil {
		return err
	}
	defer sender.Close()
	reg := obs.Registry()
	validator := &rpki.Validator{}
	g, ctx := errgroup.WithContext(ctx)
	if c.RPKISource != "" {
		g.Go(func() error { validator.Refresh(ctx, c.RPKISource, c.RPKIRefresh, log); return nil })
	}
	g.Go(func() error {
		return obs.Serve(ctx, c.MetricsListen, reg, func(ctx context.Context) error { return errors.Join(meta.Ping(ctx), routes.Ping(ctx)) })
	})
	if c.has(RoleAPI) {
		hub := live.NewHub(meta, log)
		g.Go(func() error { hub.Run(ctx); return nil })
		h := api.New(api.Deps{Routes: routes, Meta: meta, RPKI: validator, Box: box, Sender: sender, Hub: hub, Closing: ctx.Done()}, api.Config{TrustedProxies: c.TrustedProxies, PlainHTTP: c.PlainHTTP}, reg, log)
		g.Go(func() error {
			log.Info("serving the API", "listen", c.HTTPListen, "tls", c.TLSCert != "")
			return obs.ServeTLS(ctx, c.HTTPListen, h, c.TLSCert, c.TLSKey)
		})
	}
	if c.has(RoleIngest) {
		pub := live.NewPublisher(meta, log)
		g.Go(func() error { pub.Run(ctx); return nil })
		g.Go(func() error {
			return serveIngest(ctx, c, ingest.New(routes, meta, pub, c.IngestInsecure, reg, log), log)
		})
	}
	if c.has(RoleJobs) {
		runner := &jobs.Runner{Routes: routes, Meta: meta, Detector: detect.New(routes, meta, validator, c.Detect, log),
			Alerts:    alert.NewDispatcher(routes, meta, box, sender, reg, log),
			Retention: c.Retention, Log: log}
		g.Go(func() error { return runner.Run(ctx) })
	}
	return g.Wait() //nolint:wrapcheck // every part wraps its own
}

func serveIngest(ctx context.Context, c *Config, s *ingest.Server, log *slog.Logger) error {
	creds := insecure.NewCredentials()
	if c.IngestInsecure {
		log.Warn("accepting collectors without authentication; never do this outside a lab")
	} else {
		tc, err := pki.ServerTLS(c.IngestCA, c.IngestCert, c.IngestKey)
		if err != nil {
			return err
		}
		creds = credentials.NewTLS(tc)
	}
	lc := net.ListenConfig{}
	l, err := lc.Listen(ctx, "tcp", c.IngestListen)
	if err != nil {
		return fmt.Errorf("listen for collectors: %w", err)
	}
	g := s.GRPC(creds)
	stop := context.AfterFunc(ctx, g.Stop) // Collectors resend whatever was not acknowledged.
	defer stop()
	log.Info("accepting collectors", "listen", c.IngestListen)
	if err := g.Serve(l); err != nil && ctx.Err() == nil {
		return fmt.Errorf("serve collectors: %w", err)
	}
	return nil
}
