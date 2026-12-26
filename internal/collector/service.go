package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"

	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/version"
)

const (
	identityFile = "identity.key"
	serverFile   = "server.key.pub" // The key of the server that approved this collector.
	askEvery     = 5 * time.Second
	askSlowly    = time.Minute // After an administrator said no.
	settle       = time.Second
)

// Service runs a collector for as long as the process lives: it joins the
// server if it has to, starts again when its settings change, and stops
// listening to routers while the server does not accept it.
type Service struct {
	log  *slog.Logger
	id   *pki.Identity        // Nil with certificates.
	idle *prometheus.Registry // Metrics while it waits.

	mu     sync.Mutex
	file   *Config
	now    *Collector
	server string // Fingerprint of its key, once known.
	met    string // The same of the first one that answered, before it approved.
}

// NewService returns a service for a validated configuration. It makes the
// collector's key on the first run.
func NewService(cfg *Config, log *slog.Logger) (*Service, error) {
	s := &Service{file: cfg, log: log, idle: obs.Registry()}
	if !cfg.joins() {
		return s, nil
	}
	var err error
	if s.id, err = loadIdentity(cfg.Spool.Dir); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(cfg.Spool.Dir, serverFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the server's key: %w", err)
	}
	if fp := strings.TrimSpace(string(b)); pki.IsFingerprint(fp) {
		s.server = fp
	}
	return s, nil
}

func loadIdentity(dir string) (*pki.Identity, error) {
	path := filepath.Join(dir, identityFile)
	b, err := os.ReadFile(path) //nolint:gosec // inside the data directory
	if err == nil {
		id, err := pki.ParseIdentity(b)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		return id, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the collector's key: %w", err)
	}
	id, err := pki.NewIdentity()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := keep(path, id.PEM()); err != nil {
		return nil, fmt.Errorf("keep the key of the collector, for which %s must be writable: %w", dir, err)
	}
	return id, nil
}

func keep(path string, data []byte) error {
	if err := writeSync(path+".tmp", data); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path) //nolint:wrapcheck // the callers say what it is about
}

// trust remembers the key of a server that approved this collector. From then on
// it talks to no other.
func (s *Service) trust(dir, server string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server == server {
		return nil
	}
	if err := keep(filepath.Join(dir, serverFile), []byte(server+"\n")); err != nil {
		return fmt.Errorf("keep the key of the server: %w", err)
	}
	s.server = server
	return nil
}

// Fingerprint is that of the collector's key, or empty.
func (s *Service) Fingerprint() string {
	if s.id == nil {
		return ""
	}
	return s.id.Fingerprint
}

// Reload applies a changed file.
func (s *Service) Reload(file *Config) error {
	s.mu.Lock()
	now := s.now
	s.mu.Unlock()
	if now != nil {
		if err := now.Reload(file); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.file = file
	return nil
}

// Run works until the context ends. Metrics and health are there all the time:
// one that waits for an administrator is healthy, and must not be restarted.
func (s *Service) Run(ctx context.Context) error {
	addr := s.config().Metrics.Listen
	if addr == "" {
		return s.run(ctx)
	}
	g, ctx := errgroup.WithContext(ctx)
	ctx, stop := context.WithCancel(ctx)
	g.Go(func() error {
		return obs.Serve(ctx, addr, prometheus.GathererFunc(s.gather), func(context.Context) error { return nil })
	})
	g.Go(func() error { defer stop(); return s.run(ctx) })
	return g.Wait() //nolint:wrapcheck // both say what it is about
}

func (s *Service) gather() ([]*dto.MetricFamily, error) {
	s.mu.Lock()
	reg := s.idle
	if s.now != nil {
		reg = s.now.reg
	}
	s.mu.Unlock()
	return reg.Gather() //nolint:wrapcheck // for Prometheus
}

func (s *Service) run(ctx context.Context) error {
	denied := false
	for ctx.Err() == nil {
		cfg := s.config()
		if s.id != nil {
			// One that was accepted before works on while the server is away.
			m, err := stored(cfg.Spool.Dir)
			if cfg.ID = m.GetSettings().GetCollectorId(); denied || err != nil || cfg.ID == "" || cfg.Server.Fingerprint == "" {
				if cfg.ID, err = s.join(ctx); err != nil {
					return nil //nolint:nilerr // the context ended
				}
				// That can take days, in which the file may have changed.
				id := cfg.ID
				cfg = s.config()
				cfg.ID = id
			}
		} else if denied {
			if err := s.probe(ctx, &cfg); err != nil {
				return err
			}
		}
		denied = false
		cfg.Metrics.Listen = "" // It is served here.
		c, err := start(ctx, &cfg, s.id, s.log)
		if err != nil {
			return fmt.Errorf("start: %w", err)
		}
		if s.id != nil {
			c.uplink.OnConnect(func(ctx context.Context) error { return s.check(ctx, cfg.ID) })
		}
		s.mu.Lock()
		s.now = c
		s.mu.Unlock()
		err = c.Run(ctx)
		s.mu.Lock()
		s.now = nil
		s.mu.Unlock()
		switch {
		case errors.Is(err, errAgain):
			pause(ctx, settle) // Settings that change all the time must not keep it busy.
		case errors.Is(err, join.ErrDenied):
			s.log.Warn("the server does not accept this collector any more, so it stops listening to routers", "key", s.Fingerprint())
			denied = true
			if err := forget(cfg.Spool.Dir); err != nil {
				return err
			}
			pause(ctx, askEvery) // The server may say so again and again.
		case err != nil:
			return err
		}
	}
	return nil
}

// forget removes what a collector that is no longer accepted has: routes that
// nobody wants, and passwords that are no longer its business.
func forget(dir string) error {
	files, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read spool: %w", err)
	}
	for _, f := range files {
		if n := f.Name(); n == managedFile || strings.HasSuffix(n, spoolExt) {
			if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("empty the spool: %w", err)
			}
		}
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d + rand.N(d/4+1)): //nolint:gosec // jitter, not a secret
		return true
	}
}

func (s *Service) ask(ctx context.Context, cfg *Config) (*join.Answer, error) {
	pass := ""
	if cfg.Server.PassFile != "" {
		b, err := os.ReadFile(cfg.Server.PassFile)
		if err != nil {
			return nil, fmt.Errorf("read the pass: %w", err)
		}
		pass = strings.TrimSpace(string(b))
	}
	known := cfg.Server.Fingerprint
	if known == "" && pass == "" {
		s.mu.Lock()
		known = s.met // What an administrator compares has to stay the same.
		s.mu.Unlock()
	}
	a, err := join.Ask(ctx, cfg.Server.Address, s.id, known, pass, &join.Request{Name: cfg.ID, Location: cfg.Location, Version: version.Version})
	if err == nil {
		s.mu.Lock()
		s.met = a.Server
		s.mu.Unlock()
	}
	if err == nil && a.State == join.Accepted {
		err = s.trust(cfg.Spool.Dir, a.Server)
	}
	return a, err
}

// config is the file, with the key of the server if this collector knows it. One
// in the file wins, because that is how somebody tells it a new one.
func (s *Service) config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := *s.file
	if s.id != nil && cfg.Server.Fingerprint == "" {
		cfg.Server.Fingerprint = s.server
	}
	return cfg
}

// check asks before each connection whether the collector is still accepted.
// Only a clear answer ends its sessions. So does another name, because what it
// has on disk belongs to the one before.
func (s *Service) check(ctx context.Context, name string) error {
	cfg := s.config()
	a, err := s.ask(ctx, &cfg)
	switch {
	case err != nil:
		return err
	case a.State == join.Accepted && a.ID == name:
		return nil
	case a.State == join.Busy:
		return errors.New("the server is busy")
	}
	return join.ErrDenied
}

// probe waits until the server takes a collector with a certificate again,
// without starting sessions with routers that would soon end.
func (s *Service) probe(ctx context.Context, cfg *Config) error {
	creds, err := secure(cfg, nil, s.log)
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(cfg.Server.Address, grpc.WithTransportCredentials(creds))
	if err != nil {
		return fmt.Errorf("create server client: %w", err)
	}
	defer func() { _ = conn.Close() }()
	try := func() error {
		ctx, cancel := context.WithTimeout(ctx, join.Timeout)
		defer cancel()
		st, err := pb.NewCollectorServiceClient(conn).Stream(ctx)
		if err != nil {
			return fmt.Errorf("open stream: %w", err)
		}
		if err := st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Hello{Hello: &pb.Hello{CollectorId: cfg.ID,
			BootId: uint64(time.Now().UnixNano()), Version: version.Version, Location: cfg.Location}}}); err != nil {
			return fmt.Errorf("send hello: %w", err)
		}
		_, err = st.Recv()
		return err //nolint:wrapcheck // only whether there is one matters
	}
	for pause(ctx, askEvery) {
		if try() == nil {
			s.log.Info("the server accepts this collector again")
			return nil
		}
	}
	return nil
}

// join waits until the server accepts the collector, and returns its name.
func (s *Service) join(ctx context.Context) (string, error) {
	var told join.State
	var at time.Time
	for {
		cfg := s.config()
		a, err := s.ask(ctx, &cfg)
		wait := askEvery
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err() //nolint:wrapcheck // nothing to add
		case err != nil:
			s.log.Error("cannot ask the server to join", "server", cfg.Server.Address, "error", err, "key", s.id.Fingerprint)
			wait = 2 * askEvery
		case a.State == join.Accepted:
			s.log.Info("the server accepted this collector", "id", a.ID, "key", s.id.Fingerprint, "server_key", a.Server)
			return a.ID, nil
		default:
			if a.State != join.Waiting && a.State != join.Busy {
				wait = askSlowly
			}
			if a.State != told || time.Since(at) > askSlowly {
				told, at = a.State, time.Now()
				s.log.Warn("this collector is not approved yet", "state", a.State, "message", a.Message, "key", s.id.Fingerprint, "server_key", a.Server)
			}
		}
		if !pause(ctx, wait) {
			return "", ctx.Err() //nolint:wrapcheck // nothing to add
		}
	}
}
