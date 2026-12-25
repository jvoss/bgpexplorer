package collector

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/jvoss/bgpexplorer/internal/bmp"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/speaker"
	"github.com/jvoss/bgpexplorer/internal/version"
)

// Collector is an assembled collector.
type Collector struct {
	cfg      *Config // As started.
	mu       sync.Mutex
	file     *Config    // As last read.
	managed  *pb.Config // From the server. Nil until it sent one.
	log      *slog.Logger
	reg      *prometheus.Registry
	spool    *Spool
	pipeline *Pipeline
	uplink   *Uplink
	speaker  *speaker.Speaker
	station  *bmp.Station
}

// New assembles a collector and binds its listeners.
func New(ctx context.Context, cfg *Config, log *slog.Logger) (*Collector, error) {
	creds := insecure.NewCredentials()
	if cfg.Server.Insecure {
		log.Warn("server connection is not encrypted; use this for development only")
	} else {
		tc, err := pki.ClientTLS(cfg.Server.CA, cfg.Server.Cert, cfg.Server.Key, cfg.Server.Name)
		if err != nil {
			return nil, fmt.Errorf("load TLS credentials: %w", err)
		}
		creds = credentials.NewTLS(tc)
	}
	c := &Collector{cfg: cfg, file: cfg, log: log, reg: obs.Registry()}
	m := NewMetrics(c.reg)
	var err error
	if c.spool, err = OpenSpool(cfg.Spool.Dir, cfg.Spool.MaxBytes, m); err != nil {
		return nil, err
	}
	now := uint64(time.Now().UnixNano())
	boot := c.spool.Start(now)
	c.pipeline = NewPipeline(c.spool, boot, cfg.BGP.MaxPrefixes, m, log)
	if boot > now {
		log.Warn("the clock is behind what this collector recorded before; check its time synchronization", "by", time.Duration(boot-now).String()) //nolint:gosec // years at most
		c.pipeline.StartAt(boot)
	}
	c.pipeline.SetDamping(cfg.BGP.FlapLimit, heldPeriod)
	c.managed = c.remembered()
	cfg, _ = merge(cfg, c.managed)
	c.uplink = NewUplink(cfg.Server.Address, creds,
		&pb.Hello{CollectorId: cfg.ID, BootId: boot, Version: version.Version, Location: cfg.Location},
		c.spool, m, log)
	c.uplink.OnConfig(func(next *pb.Config) *pb.ConfigStatus { return c.Manage(ctx, next) })

	if cfg.speaks() {
		sc, err := cfg.Speaker()
		if err != nil {
			return nil, err
		}
		c.speaker = speaker.New(sc, c.pipeline, log)
		if err := c.speaker.Listen(ctx); err != nil {
			return nil, fmt.Errorf("start BGP: %w", err)
		}
	}
	if cfg.BMP.Listen != "" {
		routers, err := cfg.BMPRouters()
		if err != nil {
			return nil, err
		}
		c.station = bmp.New(routers, c.pipeline, log)
		c.station.SetTimeouts(0, cfg.BMP.IdleTimeout)
		if err := c.station.Listen(ctx, cfg.BMP.Listen); err != nil {
			return nil, fmt.Errorf("start BMP: %w", err)
		}
	}
	return c, nil
}

// Run operates the collector until the context ends.
func (c *Collector) Run(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	stopFlush := make(chan struct{})
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		c.pipeline.Run(stopFlush)
	}()
	context.AfterFunc(ctx, func() {
		// A restart of the collector says nothing about the network. Muting
		// the pipeline first keeps session teardown from being recorded as a
		// mass withdrawal; the server drops what does not come back.
		// Closing the spool first frees a writer that waits for space while it
		// holds the pipeline's lock.
		c.spool.Close()
		c.pipeline.Mute()
	})
	if c.speaker != nil {
		g.Go(func() error { return c.speaker.Serve(ctx) })
	}
	if c.station != nil {
		g.Go(func() error { return c.station.Serve(ctx) })
	}
	g.Go(func() error { return c.uplink.Run(ctx) })
	if addr := c.cfg.Metrics.Listen; addr != "" {
		g.Go(func() error {
			return obs.Serve(ctx, addr, c.reg, func(context.Context) error { return nil })
		})
	}
	err := g.Wait()
	close(stopFlush)
	<-flushed
	if err != nil {
		return fmt.Errorf("collector: %w", err)
	}
	return nil
}
