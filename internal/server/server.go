package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/asnames"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/bogons"
	"github.com/jvoss/bgpexplorer/internal/communities"
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/fetch"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/monitor"
	"github.com/jvoss/bgpexplorer/internal/netbox"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/sources"
	"github.com/jvoss/bgpexplorer/internal/sso"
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
	return meta.Alone(ctx, func() error { return routes.Migrate(ctx, c.Retention) })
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

// connect waits for the databases. They often start together with the server,
// and exiting would only make it take longer.
func connect(ctx context.Context, c *Config, log *slog.Logger) (*routestore.Store, *metastore.Store, error) {
	for wait := time.Second; ; wait = min(2*wait, 15*time.Second) {
		routes, meta, err := open(ctx, c)
		if err == nil {
			if err = migrate(ctx, c, routes, meta); err == nil {
				return routes, meta, nil
			}
			closeAll(routes, meta)
		}
		if errors.Is(err, metastore.ErrDSN) || errors.Is(err, routestore.ErrDSN) || ctx.Err() != nil {
			return nil, nil, err
		}
		log.Warn("waiting for the databases", "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil, nil, err
		case <-time.After(wait):
		}
	}
}

// firstAdmin makes the administrator of the settings, for people who cannot run a
// command in the container. It does nothing once there is any account, so that a
// secret that somebody forgot cannot reset a password later.
func firstAdmin(ctx context.Context, c *Config, meta *metastore.Store, log *slog.Logger) error {
	if has, err := meta.HasUsers(ctx); has || err != nil {
		return err
	}
	hash, err := auth.New(meta).HashPassword(ctx, c.AdminUser, c.AdminPassword)
	if err != nil {
		return fmt.Errorf("BGPX_ADMIN_PASSWORD: %w", err)
	}
	made, err := meta.CreateFirstUser(ctx, c.AdminUser, hash, string(auth.Admin))
	if !made || err != nil {
		return err
	}
	log.Info("made the first administrator from BGPX_ADMIN_PASSWORD", "user", c.AdminUser)
	return meta.Audit(ctx, "settings", "user.create", c.AdminUser, "", map[string]any{"role": auth.Admin})
}

// Run serves the configured roles until the context ends.
func Run(ctx context.Context, c *Config, log *slog.Logger) error {
	routes, meta, err := connect(ctx, c, log)
	if err != nil {
		return err
	}
	defer closeAll(routes, meta)
	if c.has(RoleAPI) && c.AdminPassword != "" {
		if err := firstAdmin(ctx, c, meta, log); err != nil {
			return err
		}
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
	space := &bogons.Set{}
	outside := sources.NewSet(sources.Builtin(), meta, reg)
	g, ctx := errgroup.WithContext(ctx)
	// Receiving routes needs no lists, and may run where nothing leads outside.
	lists := c.has(RoleAPI) || c.has(RoleJobs)
	if lists && c.RPKISource != "" {
		g.Go(func() error {
			obs.Keep(ctx, log, "RPKI refresh", func(ctx context.Context) { validator.Refresh(ctx, c.RPKISource, c.RPKIRefresh, log) })
			return nil
		})
	}
	g.Go(func() error {
		// Ready means started. If it depended on the databases, an outage of
		// one would take every page away instead of only what needs it.
		return obs.Serve(ctx, c.MetricsListen, reg, func(context.Context) error { return nil })
	})
	hub := live.NewHub(meta, log)
	nb := netbox.New(meta, box, reg)
	if c.has(RoleAPI) || c.has(RoleIngest) {
		g.Go(func() error { obs.Keep(ctx, log, "change feed", hub.Run); return nil })
	}
	if c.has(RoleAPI) {
		// A pool of its own keeps searches from holding up what collectors send.
		reads, err := routestore.Open(ctx, c.ClickHouse)
		if err != nil {
			return err
		}
		defer func() { _ = reads.Close() }()
		health := api.NewHealth(reads.Ping, meta.Ping)
		g.Go(func() error {
			obs.Keep(ctx, log, "health", func(ctx context.Context) { health.Run(ctx, hub, reg, log) })
			return nil
		})
		if c.Passwords != nil && !*c.Passwords && len(c.SSORoles.Admins) == 0 {
			log.Warn("passwords are off and BGPX_SSO_ADMINS is empty: only an access rule can make somebody an administrator")
		}
		ac := api.Config{HoldRoutes: c.HoldRoutes, TrustedProxies: c.TrustedProxies, PlainHTTP: c.PlainHTTP, Passwords: c.Passwords, Proxy: c.ProxyAuth, Roles: c.SSORoles, LastingKeys: c.LastingKeys, PersonalKeys: c.PersonalKeys, NoMCP: c.NoMCP, CollectorImage: c.Image, ServerAddress: c.ServerAddress, ServerAddressGuessed: c.AddressGuessed,
			KeysPauseAfter: time.Duration(c.KeyPauseDays) * 24 * time.Hour, Settings: c.Settings}
		if c.SSO != nil {
			ac.SSO = sso.New(c.SSO)
		}
		h := api.New(api.Deps{Health: health, Routes: reads, Meta: meta, RPKI: validator, Bogons: space, Box: box, Sender: sender, Hub: hub, Outside: outside, NetBox: nb, Closing: ctx.Done()}, ac, reg, log)
		g.Go(func() error {
			log.Info("serving the API", "listen", c.HTTPListen, "tls", c.TLSCert != "")
			return obs.ServeTLS(ctx, c.HTTPListen, h, c.TLSCert, c.TLSKey)
		})
	}
	if c.has(RoleIngest) {
		pub := live.NewPublisher(meta, log)
		g.Go(func() error { obs.Keep(ctx, log, "change publisher", pub.Run); return nil })
		in := ingest.New(routes, meta, pub, c.IngestInsecure, reg, log)
		in.Manage(hub, box)
		in.HoldRoutes(c.HoldRoutes)
		g.Go(func() error { obs.Keep(ctx, log, "server key", in.Identify); return nil })
		g.Go(func() error { return serveIngest(ctx, c, in, log) })
	}
	if lists && len(c.UnassignedSources) > 0 {
		g.Go(func() error {
			obs.Keep(ctx, log, "unassigned space refresh", func(ctx context.Context) {
				fetch.Repeat(ctx, "unassigned address space", 6*time.Hour, log, func(ctx context.Context) (int, error) {
					err := loadAll(ctx, c.UnassignedSources, space.Load)
					return space.Len(), err
				})
			})
			return nil
		})
	}
	if c.has(RoleJobs) {
		daily := func(what, source string, load func(context.Context, io.Reader) (int, error)) {
			if source == "" {
				return
			}
			g.Go(func() error {
				obs.Keep(ctx, log, what+" refresh", func(ctx context.Context) {
					fetch.Repeat(ctx, what, 24*time.Hour, log, func(ctx context.Context) (n int, err error) {
						err = fetch.Load(ctx, source, func(r io.Reader) (err error) { n, err = load(ctx, r); return err })
						return n, err
					})
				})
				return nil
			})
		}
		daily("AS names", c.ASNamesSource, func(ctx context.Context, r io.Reader) (int, error) {
			names, err := asnames.Parse(r)
			if err != nil {
				return 0, err
			}
			return len(names), meta.LoadPublicASNames(ctx, names)
		})
		daily("communities", c.CommunitiesSource, func(ctx context.Context, r io.Reader) (int, error) {
			es, err := communities.Parse(r)
			if err != nil {
				return 0, err
			}
			return len(es), meta.LoadPublicCommunities(ctx, es)
		})
		runner := &jobs.Runner{Routes: routes, Meta: meta, Detector: detect.New(routes, meta, validator, space, c.Detect, log),
			Monitors:  monitor.New(routes, meta, outside, log),
			Alerts:    alert.NewDispatcher(routes, meta, box, sender, reg, log),
			NetBox:    nb,
			Retention: c.Retention, AuditDays: c.AuditDays, UnusedDays: c.UnusedDays, Log: log, Stats: jobs.NewStats(reg)}
		g.Go(func() error { return runner.Run(ctx) })
	}
	return g.Wait() //nolint:wrapcheck // every part wraps its own
}

func serveIngest(ctx context.Context, c *Config, s *ingest.Server, log *slog.Logger) error {
	creds := insecure.NewCredentials()
	if c.IngestInsecure {
		log.Warn("accepting collectors without authentication; never do this outside a lab")
	} else {
		var authority *tls.Config
		if c.IngestCert != "" {
			var err error
			if authority, err = pki.ServerTLS(c.IngestCA, c.IngestCert, c.IngestKey); err != nil {
				return err
			}
		}
		creds = s.Credentials(authority)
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

// loadAll reads several sources before it hands them over, so that a failure
// of one does not leave half of the data.
func loadAll(ctx context.Context, from []string, load func(...io.Reader) error) error {
	rs := make([]io.Reader, len(from))
	for i, source := range from {
		if err := fetch.Load(ctx, source, func(r io.Reader) error {
			b, err := io.ReadAll(r)
			if err != nil {
				return fmt.Errorf("read list: %w", err)
			}
			rs[i] = bytes.NewReader(b)
			return nil
		}); err != nil {
			return err
		}
	}
	return load(rs...)
}
