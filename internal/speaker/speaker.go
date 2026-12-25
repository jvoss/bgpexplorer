package speaker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	bgpPort        = 179
	connectTimeout = 15 * time.Second
	connectRetry   = 20 * time.Second
)

// Speaker accepts and dials BGP sessions.
type Speaker struct {
	handler Handler
	log     *slog.Logger
	retry   time.Duration

	mu        sync.Mutex
	cfg       Config
	sessions  map[netip.Addr]*session
	listeners []*net.TCPListener
	dialers   map[netip.Prefix]context.CancelFunc
	wg        sync.WaitGroup
}

// New returns a speaker for a validated configuration.
func New(cfg Config, h Handler, log *slog.Logger) *Speaker {
	return &Speaker{
		cfg: cfg, handler: h, log: log, retry: connectRetry,
		sessions: map[netip.Addr]*session{},
		dialers:  map[netip.Prefix]context.CancelFunc{},
	}
}

// Listen binds the configured addresses, so that callers can drop privileges
// or report a bind failure before Serve.
func (s *Speaker) Listen(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ap := range s.cfg.Listen {
		network := "tcp4"
		if ap.Addr().Is6() {
			network = "tcp6"
		}
		lc := net.ListenConfig{}
		// Go listens with Multipath TCP by default, and the kernel refuses
		// TCP MD5 keys on MPTCP sockets.
		lc.SetMultipathTCP(false)
		l, err := lc.Listen(ctx, network, ap.String())
		if err != nil {
			s.closeListeners()
			return fmt.Errorf("listen for BGP on %s: %w", ap, err)
		}
		tl, ok := l.(*net.TCPListener)
		if !ok {
			return fmt.Errorf("listener for %s is not TCP", ap)
		}
		s.listeners = append(s.listeners, tl)
	}
	return s.applyKeys(nil, s.cfg.Neighbors)
}

// Addrs returns the bound listener addresses.
func (s *Speaker) Addrs() []net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]net.Addr, len(s.listeners))
	for i, l := range s.listeners {
		out[i] = l.Addr()
	}
	return out
}

// Serve runs until the context ends, then closes every session.
func (s *Speaker) Serve(ctx context.Context) error {
	s.mu.Lock()
	for _, l := range s.listeners {
		s.wg.Add(1)
		go s.accept(ctx, l)
	}
	s.startDialers(ctx)
	s.mu.Unlock()

	<-ctx.Done()
	s.mu.Lock()
	s.closeListeners()
	for _, sess := range s.sessions {
		sess.shutdown("collector is shutting down")
	}
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

// Reload swaps in new neighbors. Sessions whose neighbor entry is unchanged
// stay up; the rest are closed and may reconnect under the new settings.
func (s *Speaker) Reload(ctx context.Context, neighbors []Neighbor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.Neighbors = neighbors
	if err := next.Validate(); err != nil {
		return err
	}
	if err := s.applyKeys(s.cfg.Neighbors, neighbors); err != nil {
		return err
	}
	s.cfg = next
	for addr, sess := range s.sessions {
		n, ok := match(neighbors, addr)
		if !ok || !sameNeighbor(n, sess.neighbor) {
			sess.shutdown("neighbor configuration changed")
		}
	}
	for _, cancel := range s.dialers {
		cancel()
	}
	clear(s.dialers)
	s.startDialers(ctx)
	return nil
}

func sameNeighbor(a, b Neighbor) bool {
	if len(a.Families) != len(b.Families) {
		return false
	}
	for i := range a.Families {
		if a.Families[i] != b.Families[i] {
			return false
		}
	}
	return a.Name == b.Name && a.Prefix == b.Prefix && a.ASN == b.ASN && a.LocalASN == b.LocalASN &&
		a.Password == b.Password && a.AddPath == b.AddPath && a.HoldTime == b.HoldTime &&
		a.Connect == b.Connect && a.Port == b.Port && a.TTLSecurity == b.TTLSecurity
}

func (s *Speaker) closeListeners() {
	for _, l := range s.listeners {
		_ = l.Close()
	}
}

// applyKeys syncs MD5 keys onto the listening sockets. The kernel checks the
// key during the handshake, so it has to be there before the peer dials.
func (s *Speaker) applyKeys(old, neighbors []Neighbor) error {
	want := map[netip.Prefix]string{}
	for _, n := range old {
		if n.Password != "" {
			want[n.Prefix] = ""
		}
	}
	for _, n := range neighbors {
		if n.Password != "" {
			want[n.Prefix] = n.Password
		}
	}
	for _, l := range s.listeners {
		la, ok := l.Addr().(*net.TCPAddr)
		if !ok {
			continue
		}
		v6 := la.AddrPort().Addr().Unmap().Is6()
		for p, key := range want {
			if p.Addr().Is6() != v6 {
				continue
			}
			if err := withFD(l, func(fd int) error { return setMD5(fd, p, key, v6) }); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Speaker) accept(ctx context.Context, l *net.TCPListener) {
	defer s.wg.Done()
	for {
		conn, err := l.AcceptTCP()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			s.log.Warn("accept failed", "error", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		s.start(ctx, conn, Neighbor{}, false)
	}
}

func (s *Speaker) startDialers(ctx context.Context) {
	for _, n := range s.cfg.Neighbors {
		if !n.Connect {
			continue
		}
		dctx, cancel := context.WithCancel(ctx)
		s.dialers[n.Prefix] = cancel
		s.wg.Add(1)
		go s.dial(dctx, ctx, n)
	}
}

// dial keeps an outbound session up. dctx ends when the neighbor is removed;
// ctx ends with the speaker.
func (s *Speaker) dial(dctx, ctx context.Context, n Neighbor) {
	defer s.wg.Done()
	port := n.Port
	if port == 0 {
		port = bgpPort
	}
	target := net.JoinHostPort(n.Prefix.Addr().String(), strconv.Itoa(int(port)))
	d := net.Dialer{Timeout: connectTimeout, Control: func(_, _ string, c syscall.RawConn) error {
		if n.Password == "" {
			return nil
		}
		var inner error
		err := c.Control(func(fd uintptr) {
			inner = setMD5(int(fd), n.Prefix, n.Password, n.Prefix.Addr().Is6())
		})
		return errors.Join(err, inner)
	}}
	for {
		conn, err := d.DialContext(dctx, "tcp", target)
		if err != nil {
			s.log.Debug("connect failed", "peer", target, "error", err)
		} else if tc, ok := conn.(*net.TCPConn); ok {
			if done := s.start(ctx, tc, n, true); done != nil {
				<-done
			}
		}
		select {
		case <-dctx.Done():
			return
		case <-time.After(s.retry):
		}
	}
}

// start admits a connection and runs its session. It returns nil when the
// connection was refused, otherwise a channel that closes with the session.
func (s *Speaker) start(ctx context.Context, conn *net.TCPConn, n Neighbor, dialed bool) <-chan struct{} {
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		_ = conn.Close()
		return nil
	}
	addr := remote.AddrPort().Addr().Unmap().WithZone("")

	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil
	}
	if !dialed {
		if n, ok = match(s.cfg.Neighbors, addr); !ok {
			s.log.Warn("refused connection from unconfigured address", "peer", addr)
			_ = conn.Close()
			return nil
		}
	}
	if n.TTLSecurity > 0 {
		if err := withFD(conn, func(fd int) error { return setGTSM(fd, addr.Is6(), n.TTLSecurity) }); err != nil {
			s.log.Error("cannot enable TTL security, refusing session", "peer", addr, "error", err)
			_ = conn.Close()
			return nil
		}
	}
	sess := newSession(s.cfg, n, addr, conn, s.handler, s.log)
	if old := s.sessions[addr]; old != nil {
		if old.established.Load() {
			// RFC 4271 section 6.8: an established session wins a collision.
			sess.reject()
			return nil
		}
		old.shutdown("replaced by a newer connection")
	}
	s.sessions[addr] = sess
	done := make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(done)
		sess.run()
		s.mu.Lock()
		if s.sessions[addr] == sess {
			delete(s.sessions, addr)
		}
		s.mu.Unlock()
	}()
	return done
}
