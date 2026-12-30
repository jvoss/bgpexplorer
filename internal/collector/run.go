package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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

	skipped   []string          // What the server sent and the file has already.
	unsaved   error             // Why the server's part is not on disk.
	unbound   map[string]string // Ports that could not be opened yet, and why.
	restart   chan struct{}
	keeps     bool // A server asked it to keep tables.
	bmpListen []string
}

// errAgain asks for a fresh start with other settings.
var errAgain = errors.New("settings changed")

func (c *Collector) again() {
	select {
	case c.restart <- struct{}{}:
	default:
	}
}

// New assembles a collector and binds its listeners.
func New(ctx context.Context, cfg *Config, log *slog.Logger) (*Collector, error) {
	return start(ctx, cfg, nil, log)
}

func start(ctx context.Context, cfg *Config, id *pki.Identity, log *slog.Logger) (*Collector, error) {
	creds, err := secure(cfg, id, log)
	if err != nil {
		return nil, err
	}
	c := &Collector{cfg: cfg, file: cfg, log: log, reg: obs.Registry(), unbound: map[string]string{}, restart: make(chan struct{}, 1)}
	m := NewMetrics(c.reg)
	if c.spool, err = OpenSpool(cfg.Spool.Dir, cfg.Spool.MaxBytes, m); err != nil {
		return nil, err
	}
	now := uint64(time.Now().UnixNano())
	boot := c.spool.Start(now)
	c.managed = c.remembered()
	cfg, c.skipped = merge(cfg, c.managed)
	c.pipeline = NewPipeline(c.spool, boot, cfg.BGP.MaxPrefixes, m, log)
	if boot > now {
		log.Warn("the clock is behind what this collector recorded before; check its time synchronization", "by", time.Duration(boot-now).String()) //nolint:gosec // years at most
		c.pipeline.StartAt(boot)
	}
	c.spool.OnLoss(c.pipeline.Doubt)
	c.pipeline.SetDamping(cfg.BGP.FlapLimit, heldPeriod)
	c.pipeline.SettleAfter(cfg.Settle)
	c.uplink = NewUplink(cfg.Server.Address, creds,
		&pb.Hello{CollectorId: cfg.ID, BootId: boot, Version: version.Version, Location: cfg.Location, OwnSettings: c.file.alone()},
		c.spool, m, log)
	c.uplink.OnConfig(c.Manage)

	if cfg.speaks() {
		sc, err := cfg.Speaker()
		if err != nil {
			return nil, err
		}
		c.speaker = speaker.New(sc, c.pipeline, log)
		if err := c.speaker.Listen(ctx); err != nil {
			if c.file.alone() {
				return nil, fmt.Errorf("start BGP: %w", err)
			}
			c.unbound["BGP"] = notOpen(err)
		}
	}
	if cfg.BMP.Listen != "" {
		routers, err := cfg.BMPRouters()
		if err != nil {
			return nil, err
		}
		c.station = bmp.New(routers, c.pipeline, log)
		c.station.SetTimeouts(0, cfg.BMP.IdleTimeout)
		c.bmpListen = append([]string{cfg.BMP.Listen}, cfg.BMP.also...)
		if err := c.station.Listen(ctx, c.bmpListen...); err != nil {
			if c.file.alone() {
				return nil, fmt.Errorf("start BMP: %w", err)
			}
			c.unbound["BMP"] = notOpen(err)
		}
	}
	return c, nil
}

// secure returns what the collector and the server prove themselves with.
func secure(cfg *Config, id *pki.Identity, log *slog.Logger) (credentials.TransportCredentials, error) {
	creds := insecure.NewCredentials()
	switch {
	case cfg.joins():
		if id == nil {
			return nil, errors.New("a collector that joins runs as a service")
		}
		creds = credentials.NewTLS(id.Client(cfg.Server.Fingerprint, pki.ProtoKey))
	case cfg.Server.Insecure:
		log.Warn("server connection is not encrypted; use this for development only")
	default:
		tc, err := pki.ClientTLS(cfg.Server.CA, cfg.Server.Cert, cfg.Server.Key, cfg.Server.Name)
		if err != nil {
			return nil, fmt.Errorf("load TLS credentials: %w", err)
		}
		creds = credentials.NewTLS(tc)
	}
	return creds, nil
}

// notOpen explains why a port could not be opened. Whoever reads it sits at the
// web interface and not at the machine.
func notOpen(err error) string {
	why := err.Error()
	if errors.Is(err, fs.ErrPermission) {
		why += ". The machine has to allow it: set net.ipv4.ip_unprivileged_port_start to 179 with sysctl"
	}
	return "it could not " + why + ". It keeps trying"
}

// serve runs a part once its port is open. A mistake in settings from the
// server must not end the collector, or nobody could correct it from there.
func (c *Collector) serve(ctx context.Context, name string, listen, serve func(context.Context) error) error {
	for {
		c.mu.Lock()
		why, closed := c.unbound[name]
		c.mu.Unlock()
		if !closed {
			return serve(ctx)
		}
		c.log.Error("cannot open a port", "for", name, "error", why)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryPort):
		}
		c.mu.Lock()
		if err := listen(ctx); err != nil {
			c.unbound[name] = notOpen(err)
		} else {
			delete(c.unbound, name)
		}
		s := c.status()
		c.mu.Unlock()
		c.uplink.Report(s)
	}
}

// retryPort is how long to wait before another try to open a port.
const retryPort = 10 * time.Second

// Run operates the collector until the context ends. It returns errAgain when
// it has to be started anew, and join.ErrDenied when the server does not accept
// it any more.
func (c *Collector) Run(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	stopFlush := make(chan struct{})
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		c.pipeline.Run(stopFlush)
	}()
	// Sessions end only after the pipeline is mute. A restart of the collector
	// says nothing about the network, and must not be recorded as a mass
	// withdrawal. The server drops what does not come back.
	sessions, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	muted := make(chan struct{})
	context.AfterFunc(ctx, func() {
		defer close(muted)
		c.pipeline.Mute()
		end()
		// This frees a writer that waits for space while it holds the
		// pipeline's lock, which Flush needs. It can take long on a slow disk.
		c.spool.Close()
		c.pipeline.Flush()
	})
	if c.speaker != nil {
		g.Go(func() error { return c.serve(sessions, "BGP", c.speaker.Listen, c.speaker.Serve) })
	}
	if c.station != nil {
		g.Go(func() error {
			return c.serve(sessions, "BMP", func(ctx context.Context) error { return c.station.Listen(ctx, c.bmpListen...) }, c.station.Serve)
		})
	}
	g.Go(func() error { return c.uplink.Run(ctx) })
	g.Go(func() error {
		select {
		case <-ctx.Done():
			return nil
		case <-c.restart:
			return errAgain
		}
	})
	if addr := c.cfg.Metrics.Listen; addr != "" {
		g.Go(func() error {
			return obs.Serve(ctx, addr, c.reg, func(context.Context) error { return nil })
		})
	}
	err := g.Wait() // Ends the context as well.
	<-muted
	close(stopFlush)
	<-flushed
	if err != nil {
		return fmt.Errorf("collector: %w", err)
	}
	return nil
}
