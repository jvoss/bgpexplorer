package speaker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"

	"github.com/jvoss/bgpexplorer/internal/damp"
)

const (
	bgpPort        = 179
	connectTimeout = 15 * time.Second
	connectRetry   = 20 * time.Second
	firstRetry     = 2 * time.Second
)

// Speaker accepts and dials BGP sessions.
type Speaker struct {
	handler Handler
	log     *slog.Logger
	retry   time.Duration
	gate    *damp.Gate

	mu        sync.Mutex
	cfg       Config
	sessions  map[netip.Addr]*session
	listeners []*net.TCPListener
	dialers   map[netip.Prefix]dialer
	wg        sync.WaitGroup
	dialAll   func() // Starts missing dialers. Nil unless Serve runs.
}

// dialer is an outbound connection that is kept up.
type dialer struct {
	stop     context.CancelFunc
	neighbor Neighbor
}

// New returns a speaker for a validated configuration.
func New(cfg Config, h Handler, log *slog.Logger) *Speaker {
	return &Speaker{
		cfg: cfg, handler: h, log: log, retry: connectRetry, gate: damp.New(nil),
		sessions: map[netip.Addr]*session{},
		dialers:  map[netip.Prefix]dialer{},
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
		lc := net.ListenConfig{Control: Protect(keys(s.cfg.Neighbors))}
		// Go listens with Multipath TCP by default, and the kernel refuses
		// TCP MD5 keys on MPTCP sockets.
		lc.SetMultipathTCP(false)
		l, err := lc.Listen(ctx, network, ap.String())
		if len(s.listeners) > 0 && noIPv6(ap, err) {
			s.log.Info("this machine has no IPv6, listening for BGP on IPv4 only")
			continue
		}
		if err != nil {
			s.closeListeners()
			return fmt.Errorf("listen for BGP on %s: %w", ap, err)
		}
		tl, ok := l.(*net.TCPListener)
		if !ok {
			s.closeListeners()
			return fmt.Errorf("listener for %s is not TCP", ap)
		}
		s.listeners = append(s.listeners, tl)
	}
	return nil
}

// noIPv6 recognizes all addresses of a machine whose kernel has IPv6 off.
func noIPv6(ap netip.AddrPort, err error) bool {
	return ap.Addr() == netip.IPv6Unspecified() && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL))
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
	s.dialAll = func() { s.startDialers(ctx) }
	s.dialAll()
	s.mu.Unlock()

	<-ctx.Done()
	s.mu.Lock()
	s.dialAll = nil
	for p, d := range s.dialers {
		d.stop()
		delete(s.dialers, p)
	}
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
// Sessions that it opens end with Serve, whoever calls this.
func (s *Speaker) Reload(neighbors []Neighbor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.Neighbors = neighbors
	if err := next.Validate(); err != nil {
		return err
	}
	if err := ApplyKeys(s.listeners, keys(s.cfg.Neighbors), keys(neighbors)); err != nil {
		return err
	}
	s.cfg = next
	s.gate.Reset()
	for addr, sess := range s.sessions {
		n, ok := match(neighbors, addr)
		if !ok || !sameNeighbor(n, sess.neighbor) {
			sess.unwanted.Store(true)
			sess.shutdown("neighbor configuration changed")
			continue
		}
		about := n.about()
		if reflect.DeepEqual(sess.about.Swap(about), about) {
			continue
		}
		if d, ok := s.handler.(Describer); ok && sess.established.Load() {
			go d.Describe("bgp", addr.String(), *about) // It may wait for a full spool.
		}
	}
	for p, d := range s.dialers {
		i := slices.IndexFunc(neighbors, func(n Neighbor) bool { return n.Prefix == p })
		if i < 0 || !neighbors[i].Connect || !sameNeighbor(neighbors[i], d.neighbor) {
			d.stop()
			delete(s.dialers, p)
		}
	}
	if s.dialAll != nil {
		s.dialAll()
	}
	return nil
}

// sameNeighbor reports whether a session may stay. What only describes the
// router is no reason to reset it.
func sameNeighbor(a, b Neighbor) bool {
	a.Location, a.Addresses, b.Location, b.Addresses = "", nil, "", nil
	return reflect.DeepEqual(a, b)
}

func (s *Speaker) closeListeners() {
	for _, l := range s.listeners {
		_ = l.Close()
	}
	s.listeners = nil
}

func keys(ns []Neighbor) map[netip.Prefix]string {
	out := map[netip.Prefix]string{}
	for i := range ns {
		out[ns[i].Prefix] = ns[i].Password
	}
	return out
}

// Protect sets MD5 keys on a socket before it listens, as the Control of a
// net.ListenConfig, so that no connection can get in before them. The kernel
// checks the key during the handshake. From an address with a key it takes
// nothing else.
func Protect(keys map[netip.Prefix]string) func(network, address string, c syscall.RawConn) error {
	return func(network, _ string, c syscall.RawConn) error {
		var err error
		return errors.Join(c.Control(func(fd uintptr) { err = setKeys(int(fd), nil, keys, network == "tcp6") }), err)
	}
}

// ApplyKeys changes the MD5 keys of listening sockets. If it fails, those that
// were there still are, and nobody gets in unsigned who could not before.
func ApplyKeys(listeners []*net.TCPListener, old, now map[netip.Prefix]string) error {
	for i, l := range listeners {
		if err := withFD(l, func(fd int) error { return setKeys(fd, old, now, onIPv6(l)) }); err != nil {
			for _, before := range listeners[:i] {
				_ = withFD(before, func(fd int) error { return setKeys(fd, now, old, onIPv6(before)) })
			}
			return err
		}
	}
	return nil
}

func onIPv6(l *net.TCPListener) bool {
	a, ok := l.Addr().(*net.TCPAddr)
	return ok && a.AddrPort().Addr().Unmap().Is6()
}

// setKeys adds and changes keys first, which can fail, because the kernel has a
// limit. Only then it removes those that are not needed any more.
func setKeys(fd int, old, now map[netip.Prefix]string, v6 bool) error {
	set := func(p netip.Prefix, key string) error {
		if p.Addr().Is6() && !v6 {
			return nil
		}
		err := setMD5(fd, p, key, v6)
		if key == "" && errors.Is(err, syscall.ENOENT) {
			return nil // One that is gone needs no removal.
		}
		return err
	}
	var done []netip.Prefix
	for p, key := range now {
		if key == "" || old[p] == key {
			continue
		}
		done = append(done, p)
		if err := set(p, key); err != nil {
			for _, p := range done {
				_ = set(p, old[p])
			}
			if errors.Is(err, syscall.ENOMEM) {
				err = fmt.Errorf("%w. The kernel has no room for so many passwords. Raise net.core.optmem_max, or let routers share a range with one password", err)
			}
			return err
		}
	}
	for p, key := range old {
		if key != "" && now[p] == "" {
			if err := set(p, ""); err != nil {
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
		if _, runs := s.dialers[n.Prefix]; runs || !n.Connect {
			continue
		}
		dctx, cancel := context.WithCancel(ctx)
		s.dialers[n.Prefix] = dialer{cancel, n}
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
	// Retry quickly at first: a router that has just started often refuses the
	// first attempt. Back off when it keeps failing.
	wait := min(firstRetry, s.retry)
	for {
		// The router may have connected first. One session is enough.
		if done := s.established(n.Prefix.Addr()); done != nil {
			select {
			case <-dctx.Done():
				return
			case <-done:
			}
		}
		began := time.Now()
		conn, err := d.DialContext(dctx, "tcp", target)
		if err != nil {
			s.log.Debug("connect failed", "peer", target, "error", err)
		} else if tc, ok := conn.(*net.TCPConn); ok {
			if done := s.start(ctx, tc, n, true); done != nil {
				<-done
			}
		}
		if time.Since(began) > time.Minute {
			wait = min(firstRetry, s.retry)
		}
		select {
		case <-dctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, s.retry)
	}
}

// established returns what closes with the session of a router, or nil when
// there is none.
func (s *Speaker) established(addr netip.Addr) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[addr.Unmap()]; sess != nil && sess.established.Load() {
		return sess.done
	}
	return nil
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
	// What describes the router may have changed since the dialer started.
	if now, found := match(s.cfg.Neighbors, addr); !dialed || (found && sameNeighbor(now, n.at(addr))) {
		if n, ok = now, found; !ok {
			s.log.Warn("refused connection from unconfigured address", "peer", addr)
			_ = conn.Close()
			return nil
		}
	} else {
		n = n.at(addr)
	}
	if n.TTLSecurity > 0 {
		if err := withFD(conn, func(fd int) error { return setGTSM(fd, addr.Is6(), n.TTLSecurity) }); err != nil {
			s.log.Error("cannot enable TTL security, refusing session", "peer", addr, "error", err)
			_ = conn.Close()
			return nil
		}
	}
	sess := newSession(s.cfg, n, addr, conn, s.handler, s.log)
	if wait := s.gate.Wait(addr); wait > 0 {
		s.log.Debug("refused a router that keeps resetting its session", "peer", addr, "for", wait.String())
		sess.refuse(bgp.BGP_ERROR_SUB_CONNECTION_REJECTED)
		return nil
	}
	if old := s.sessions[addr]; old != nil {
		if old.established.Load() {
			// RFC 4271 section 6.8: an established session wins a collision.
			sess.refuse(bgp.BGP_ERROR_SUB_CONNECTION_COLLISION_RESOLUTION)
			return nil
		}
		old.shutdown("replaced by a newer connection")
	}
	s.sessions[addr] = sess
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(sess.done)
		s.guard(sess)
		// In one step, or a router that may come back collides with the
		// session that it just lost.
		s.mu.Lock()
		s.settle(sess)
		if s.sessions[addr] == sess {
			delete(s.sessions, addr)
		}
		s.mu.Unlock()
	}()
	return sess.done
}

// guard keeps a fault in one session from ending the collector.
func (s *Speaker) guard(sess *session) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("session failed unexpectedly", "peer", sess.addr, "panic", p, "stack", string(debug.Stack()))
			_ = sess.conn.Close()
			if sess.established.Load() {
				s.handler.PeerDown(sess.peer, "internal error in the collector", Gone) // Its last changes may not have gone out.
			}
		}
	}()
	sess.run()
}

// settle decides when a router whose session ended may come back.
func (s *Speaker) settle(sess *session) {
	if !sess.established.Load() || sess.stopReason.Load() != nil {
		return // It cost nothing, or we ended it.
	}
	if wait := s.gate.Ended(sess.addr, time.Since(sess.began), sess.overLimit); wait > 0 {
		s.log.Warn("router keeps resetting its session, refusing it for a while", "peer", sess.addr, "name", sess.neighbor.Name, "for", wait.String())
	}
}
