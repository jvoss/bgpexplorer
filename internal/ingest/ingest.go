// Package ingest receives batches from collectors and stores them.
package ingest

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	_ "google.golang.org/grpc/encoding/gzip" // Lets collectors compress.
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

const (
	maxMessageSize  = 64 << 20
	heartbeat       = 30 * time.Second
	storeTimeout    = 2 * time.Minute // The collector sends the batch again.
	registerTimeout = 30 * time.Second
	// maxAhead is how far the clock of a collector may be ahead. What comes from
	// the future would hide everything that happens until then.
	maxAhead = 5 * time.Minute
	// behind is the age of changes that waited for the server.
	behind = time.Minute
)

// Server implements the collector service.
type Server struct {
	pb.UnimplementedCollectorServiceServer

	routes   *routestore.Store
	meta     *metastore.Store
	pub      *live.Publisher
	log      *slog.Logger
	insecure bool
	hub      *live.Hub
	box      *alert.Box
	hold     *uint32 // Seconds.
	beat     time.Duration
	register time.Duration
	identity atomic.Pointer[pki.Identity]
	asking   *auth.Limiter                   // Whoever proves a key, by network, or by key if it is known.
	accepted atomic.Pointer[map[string]bool] // Keys of collectors, as of a moment ago.
	given    atomic.Pointer[givenNames]
	open     atomic.Pointer[openTables]
	lookups  chan struct{} // Places for database work that strangers cause.
	requests chan struct{}

	streams         prometheus.Gauge
	batches, stored *prometheus.CounterVec
	rejected        prometheus.Counter
	lag             *prometheus.GaugeVec
}

// New returns a server. With allowInsecure it accepts collectors that present
// no certificate, for development.
func New(routes *routestore.Store, meta *metastore.Store, pub *live.Publisher, allowInsecure bool, reg prometheus.Registerer, log *slog.Logger) *Server {
	s := &Server{
		routes: routes, meta: meta, pub: pub, log: log, insecure: allowInsecure, beat: heartbeat, register: registerTimeout,
		asking: auth.NewLimiter(joinRate, joinBurst), lookups: make(chan struct{}, maxLookups), requests: make(chan struct{}, maxAsking),
		streams:  prometheus.NewGauge(prometheus.GaugeOpts{Name: "bgpx_ingest_streams", Help: "Connected collectors."}),
		batches:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bgpx_ingest_batches_total", Help: "Batches stored."}, []string{"collector"}),
		stored:   prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bgpx_ingest_route_changes_total", Help: "Route changes stored."}, []string{"collector"}),
		rejected: prometheus.NewCounter(prometheus.CounterOpts{Name: "bgpx_ingest_rejected_batches_total", Help: "Batches dropped because they were invalid."}),
		lag:      prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "bgpx_ingest_lag_seconds", Help: "Age of the newest change in the last batch stored."}, []string{"collector"}),
	}
	reg.MustRegister(s.streams, s.batches, s.stored, s.rejected, s.lag)
	return s
}

// SetHeartbeat changes how often a connected collector is marked as seen.
func (s *Server) SetHeartbeat(d time.Duration) { s.beat = d }

// SetRegisterTimeout changes how long noting that a collector came may take.
func (s *Server) SetRegisterTimeout(d time.Duration) { s.register = d }

// GRPC wraps the service in a server with limits suited to a few long streams.
func (s *Server) GRPC(creds credentials.TransportCredentials) *grpc.Server {
	g := grpc.NewServer(
		grpc.Creds(creds),
		grpc.StreamInterceptor(func(srv any, st grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			err := obs.Try(func() error { return next(srv, st) })
			if err != nil && status.Code(err) == codes.Unknown {
				s.log.Error("collector stream failed", "error", err)
				return status.Error(codes.Internal, "internal error")
			}
			return err
		}),
		grpc.MaxRecvMsgSize(maxMessageSize),
		grpc.MaxConcurrentStreams(4),
		grpc.ConnectionTimeout(15*time.Second),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 15 * time.Second, PermitWithoutStream: true}),
	)
	pb.RegisterCollectorServiceServer(g, s)
	return g
}

// Stream serves one collector until it disconnects.
func (s *Server) Stream(st pb.CollectorService_StreamServer) error {
	ctx := st.Context()
	// Who it is comes first. Whoever is nobody does not get to send anything.
	who, err := s.identify(ctx)
	if err != nil {
		return err
	}
	first, err := st.Recv()
	if err != nil {
		return status.Error(codes.InvalidArgument, "expected a hello")
	}
	hello := first.GetHello()
	if hello.GetCollectorId() == "" || hello.GetBootId() == 0 {
		return status.Error(codes.InvalidArgument, "expected a hello")
	}
	id, remote := hello.GetCollectorId(), who.remote
	if err := s.authorize(ctx, who, id); err != nil {
		s.log.Warn("refused collector", "collector", id, "remote", remote, "error", err)
		return err
	}
	log := s.log.With("collector", id)
	if err := s.onTime(ctx, id, hello.GetBootId(), log); err != nil {
		return err
	}
	stream := rand.Text()
	gone := func(ctx context.Context) {
		// Another collector may see the same routers. If this fails, the
		// periodic job catches up.
		if s.meta.CollectorOffline(ctx, id, stream) == nil {
			_ = s.meta.Elect(ctx)
		}
	}
	// Finished even if the collector has left by now. A commit that is cut off
	// may still count, and then nobody would note that it is gone.
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.register)
	defer cancel()
	if err := s.meta.CollectorOnline(octx, &metastore.Collector{
		Stream: stream, Joined: who.key != "", OwnSettings: hello.GetOwnSettings(),
		ID: id, Location: join.Clean(hello.GetLocation(), 100), Version: join.Clean(hello.GetVersion(), 50), RemoteAddr: remote,
		BootID: int64(hello.GetBootId()), //nolint:gosec // nanoseconds fit until 2262
	}); err != nil {
		switch {
		case errors.Is(err, metastore.ErrStale):
			// It has to start anew, or it would send no more than changes.
			log.Info("told a collector to start anew, because its routes were withdrawn")
			return status.Error(codes.PermissionDenied, join.Denied)
		case errors.Is(err, metastore.ErrRevoked), errors.Is(err, metastore.ErrNotFound):
			return status.Error(codes.PermissionDenied, join.Denied)
		case errors.Is(err, metastore.ErrPurging):
			return status.Error(codes.Unavailable, err.Error())
		}
		log.Error("could not register collector", "error", err)
		// It may be registered all the same, if only the answer was late.
		gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), registerTimeout)
		defer cancel()
		gone(gctx)
		return status.Error(codes.Unavailable, "storage is unavailable")
	}
	s.streams.Inc()
	log.Info("collector connected", "remote", remote, "version", hello.GetVersion())
	defer func() {
		s.streams.Dec()
		log.Info("collector disconnected")
		gone(context.WithoutCancel(ctx))
	}()

	hbDone := make(chan struct{})
	defer close(hbDone)
	go s.heartbeat(ctx, id, stream, hbDone)

	var sending sync.Mutex // A stream allows one sender at a time.
	send := func(r *pb.StreamResponse) error {
		sending.Lock()
		defer sending.Unlock()
		return st.Send(r)
	}
	if err := send(&pb.StreamResponse{}); err != nil {
		return fmt.Errorf("acknowledge hello: %w", err)
	}
	denied := make(chan struct{}, 1)
	if s.hub != nil {
		cctx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			obs.Keep(cctx, log, "collector configuration", func(ctx context.Context) { s.configure(ctx, id, who.key, log, send, denied) })
		}()
		defer func() { stop(); <-done }() // Nobody may send once this function returns.
	}
	d := &delivery{s: s, st: st, id: id, send: send, tracker: syncTracker{}, log: log}
	ended := make(chan error, 1)
	rctx, halt := context.WithCancel(ctx)
	defer halt()
	go func() { ended <- obs.Try(func() error { return d.receive(rctx) }) }()
	select {
	case err := <-ended:
		return err
	case <-denied:
	}
	// Its access was withdrawn. Its routes are withdrawn once this returns, so
	// nothing may be stored after it.
	// What is being stored is finished first: ClickHouse may still keep it after
	// a cancellation, at a time that nobody knows.
	d.stop()
	halt()
	log.Warn("ended the connection of a collector that is no longer accepted", "remote", remote)
	return status.Error(codes.PermissionDenied, join.Denied)
}

// delivery is what one collector sends over one connection.
type delivery struct {
	s       *Server
	st      pb.CollectorService_StreamServer
	id      string
	send    func(*pb.StreamResponse) error
	tracker syncTracker
	idle    standby
	log     *slog.Logger

	mu   sync.Mutex // Held while something is stored.
	over bool
}

func (d *delivery) stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.over = true
}

func (d *delivery) receive(ctx context.Context) error {
	for {
		req, err := d.st.Recv()
		switch {
		case errors.Is(err, io.EOF), ctx.Err() != nil:
			return nil //nolint:nilerr // the connection has ended
		case err != nil:
			return fmt.Errorf("receive batch: %w", err)
		}
		if err := d.take(ctx, req); err != nil {
			return err
		}
	}
}

func (d *delivery) take(ctx context.Context, req *pb.StreamRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.over {
		return status.Error(codes.PermissionDenied, join.Denied)
	}
	if r := req.GetConfigStatus(); r != nil {
		if err := d.s.meta.ConfigReported(ctx, d.id, join.Clean(r.GetRevision(), 100), join.Clean(r.GetProblem(), 2000)); err != nil {
			d.log.Error("could not record the state of the configuration", "error", err)
		}
		return nil
	}
	b := req.GetBatch()
	if b.GetSeq() == 0 {
		return status.Error(codes.InvalidArgument, "expected a batch")
	}
	if err := d.s.onTime(ctx, d.id, newest(b), d.log); err != nil {
		return err
	}
	if err := d.s.store(ctx, d.id, b, d.tracker, &d.idle, d.log); err != nil {
		// The collector keeps the batch and sends it again.
		d.log.Error("could not store batch", "error", err, "seq", b.GetSeq())
		return status.Error(codes.Unavailable, "storage is unavailable")
	}
	if err := d.send(&pb.StreamResponse{AckBootId: b.GetBootId(), AckSeq: b.GetSeq()}); err != nil {
		return fmt.Errorf("acknowledge batch: %w", err)
	}
	return nil
}

// newest returns the latest time in a batch.
func newest(b *pb.Batch) uint64 {
	var t uint64
	for _, r := range b.GetRoutes() {
		t = max(t, r.GetSeq())
	}
	for _, c := range b.GetControls() {
		t = max(t, c.GetSeq())
	}
	for _, p := range b.GetPeers() {
		t = max(t, p.GetSessionId())
	}
	return t
}

// onTime refuses a collector whose clock is ahead, and says so on its page.
func (s *Server) onTime(ctx context.Context, id string, t uint64, log *slog.Logger) error {
	ahead := time.Until(time.Unix(0, int64(t))) //nolint:gosec // nanoseconds fit until 2262
	if ahead < maxAhead {
		return nil
	}
	why := fmt.Sprintf("Its clock is %s ahead of the server. Correct it, empty its spool folder and restart it.", ahead.Round(time.Minute))
	log.Error("refused a collector whose clock is ahead", "by", ahead.String())
	if err := s.meta.CollectorRefused(ctx, id, why); err != nil {
		log.Error("could not record the refusal", "error", err)
	}
	return status.Error(codes.FailedPrecondition, why)
}

// identity is what a connection has proven.
type identity struct {
	collector string // Empty for one without any proof, in a lab.
	key       string // Its fingerprint. Empty for one with a certificate.
	remote    string
}

func (s *Server) identify(ctx context.Context) (identity, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return identity{}, status.Error(codes.Unauthenticated, "no peer information")
	}
	who := identity{remote: p.Addr.String()}
	switch info := p.AuthInfo.(type) {
	case keyInfo:
		who.collector, who.key = info.collector, info.fingerprint
		return who, nil
	case credentials.TLSInfo:
		if len(info.State.VerifiedChains) > 0 {
			who.collector = info.State.VerifiedChains[0][0].Subject.CommonName
			return who, nil
		}
	}
	if s.insecure {
		return who, nil
	}
	return who, status.Error(codes.Unauthenticated, "a client certificate is required")
}

// authorize ties the name that a collector claims to what it has proven.
func (s *Server) authorize(ctx context.Context, who identity, id string) error {
	if who.collector != id && !s.insecure {
		return status.Errorf(codes.PermissionDenied, "certificate for %q cannot act as %q", who.collector, id)
	}
	ok, err := s.meta.Admitted(ctx, id, who.key)
	if err != nil {
		return status.Error(codes.Unavailable, "storage is unavailable")
	}
	if !ok {
		return status.Error(codes.PermissionDenied, join.Denied)
	}
	return nil
}

func (s *Server) heartbeat(ctx context.Context, id, stream string, done <-chan struct{}) {
	t := time.NewTicker(s.beat)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if err := s.meta.CollectorSeen(ctx, id, stream); err != nil && !errors.Is(err, metastore.ErrNotFound) && ctx.Err() == nil {
				s.log.Warn("could not record heartbeat", "collector", id, "error", err)
			}
		}
	}
}

// store writes one batch. A batch that makes it panic would do so again, so it
// is dropped like any other that cannot be stored.
func (s *Server) store(ctx context.Context, id string, b *pb.Batch, sync syncTracker, idle *standby, log *slog.Logger) (err error) {
	defer func() {
		if p := recover(); p != nil {
			s.rejected.Inc()
			log.Error("dropped a batch that cannot be handled", "panic", p, "stack", string(debug.Stack()), "seq", b.GetSeq())
			err = nil
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return s.storeBatch(ctx, id, b, sync, idle, log)
}

func (s *Server) storeBatch(ctx context.Context, id string, b *pb.Batch, sync syncTracker, idle *standby, log *slog.Logger) error {
	if err := idle.refresh(ctx, s.meta, id); err != nil {
		return err
	}
	if t := newest(b); time.Since(time.Unix(0, int64(t))) > behind && time.Since(idle.behind) > behind/6 { //nolint:gosec // nanoseconds fit until 2262
		if err := s.meta.CollectorBehind(ctx, id); err != nil {
			return err
		}
		idle.behind = time.Now()
	}
	names, err := s.names(ctx)
	if err != nil {
		return err
	}
	for _, p := range b.GetPeers() {
		p.RouterName = cmp.Or(names[p.GetRouter()], p.GetRouterName())
	}
	err = s.routes.Insert(ctx, id, b, idle.peers)
	if errors.Is(err, routestore.ErrInvalidBatch) {
		// Retrying cannot help, and refusing would wedge the collector.
		s.rejected.Inc()
		log.Error("dropped an invalid batch", "error", err, "seq", b.GetSeq())
		return nil
	}
	if err != nil {
		return err
	}
	open, err := s.openTables(ctx)
	if err != nil {
		return err
	}
	s.announce(b, open)
	for _, c := range b.GetControls() {
		err := s.control(ctx, id, c, sync, idle)
		if metastore.Unstorable(err) {
			// Refusing it would hold back every router of the collector.
			s.rejected.Inc()
			log.Error("dropped news about a session that cannot be stored", "error", err, "seq", b.GetSeq())
			continue
		}
		if err != nil {
			return err
		}
	}
	s.batches.WithLabelValues(id).Inc()
	s.stored.WithLabelValues(id).Add(float64(len(b.GetRoutes())))
	if n := len(b.GetRoutes()); n > 0 {
		at := time.Unix(0, int64(b.GetRoutes()[n-1].GetSeq())) //nolint:gosec // nanoseconds fit until 2262
		s.lag.WithLabelValues(id).Set(time.Since(at).Seconds())
	}
	return nil
}

// openChanges counts the changes that guests may know of: public addresses in the
// global table, and in the VRFs that are open to them.
func openChanges(b *pb.Batch, open map[metastore.Table]bool) int {
	public, n := routestore.Scope{Global: true}, 0
	for _, r := range b.GetRoutes() {
		p := b.GetPeers()[r.GetPeer()]
		if r.GetRd() != "" || !strings.HasPrefix(r.GetFamily(), "ipv") ||
			p.GetDistinguisher() != "" && !open[metastore.Table{Router: p.GetRouterName(), RD: p.GetDistinguisher()}] {
			continue
		}
		if a, ok := netip.AddrFromSlice(r.GetAddr()); ok && public.Allows(netip.PrefixFrom(a.Unmap(), int(r.GetPrefixLen()))) {
			n++
		}
	}
	return n
}

// announce tells open pages which destinations changed.
func (s *Server) announce(b *pb.Batch, open map[metastore.Table]bool) {
	if len(b.GetRoutes()) == 0 {
		return
	}
	s.pub.Changed(len(b.GetRoutes()), openChanges(b, open), func(yield func(string) bool) {
		for _, r := range b.GetRoutes() {
			if !yield(r.GetNlri()) {
				return
			}
			if a, ok := netip.AddrFromSlice(r.GetAddr()); ok && r.GetEvpn() != nil { // Its NLRI is not a prefix.
				if !yield(netip.PrefixFrom(a.Unmap(), int(r.GetPrefixLen())).String()) {
					return
				}
			}
		}
	})
}

func (s *Server) control(ctx context.Context, id string, c *pb.Control, sync syncTracker, idle *standby) error {
	at := time.Unix(0, int64(c.GetSeq())) //nolint:gosec // nanoseconds fit until 2262
	switch v := c.GetBody().(type) {
	case *pb.Control_PeerUp:
		p := record(id, v.PeerUp.GetPeer())
		p.Since = at
		sync.start(p)
		if err := s.meta.PeerUp(ctx, p); err != nil {
			return err
		}
		return idle.elect(ctx, s.meta, id, p.ID)
	case *pb.Control_PeerDown:
		p := v.PeerDown.GetPeer()
		if v.PeerDown.GetKept() {
			if err := s.meta.PeerKept(ctx, record(id, p), at, v.PeerDown.GetReason()); err != nil {
				return err
			}
			return idle.elect(ctx, s.meta, id, p.GetId())
		}
		// Routes first: if the second step fails, the retry repeats both.
		if err := s.withdraw(ctx, id, p, c.GetSeq(), c.GetSeq()); err != nil {
			return err
		}
		if err := s.meta.PeerDown(ctx, record(id, p), at, v.PeerDown.GetReason()); err != nil {
			return err
		}
		return idle.elect(ctx, s.meta, id, p.GetId())
	case *pb.Control_TableLost:
		// It stands for the end of the session, which came before.
		p := v.TableLost.GetPeer()
		if err := s.withdraw(ctx, id, p, v.TableLost.GetDropped(), c.GetSeq()); err != nil {
			return err
		}
		return s.meta.TableLost(ctx, record(id, p))
	case *pb.Control_Missing:
		return s.meta.QueueMissing(ctx, id, v.Missing.GetPeer().GetId(), int64(c.GetSeq()), v.Missing.GetKeys()) //nolint:gosec // nanoseconds fit until 2262
	case *pb.Control_RouterInfo:
		r := v.RouterInfo
		return s.meta.DescribeRouter(ctx, id, r.GetSource(), r.GetRouter(), r.GetLocation(), r.GetAddresses())
	case *pb.Control_TableSizes:
		sizes := make([]routestore.Size, len(v.TableSizes.GetSizes()))
		for i, x := range v.TableSizes.GetSizes() {
			sizes[i] = routestore.Size{PeerID: x.GetPeerId(), Family: x.GetFamily(), Routes: x.GetRoutes()}
		}
		if err := s.routes.SaveSizes(ctx, id, c.GetSeq(), sizes); err != nil {
			return err
		}
		var counts []routestore.RouterCount
		for _, r := range v.TableSizes.GetCounts() {
			for _, x := range r.GetCounts() {
				counts = append(counts, routestore.RouterCount{PeerID: r.GetPeerId(), Kind: x.GetKind(), Family: x.GetFamily(), Value: x.GetValue(), Held: x.Held})
			}
		}
		return s.routes.SaveRouterCounts(ctx, id, c.GetSeq(), counts)
	case *pb.Control_EndOfRib:
		// The initial table of this family is complete, so anything left from
		// an earlier session is gone. Other families wait for their own marker
		// or the periodic job.
		p := v.EndOfRib.GetPeer()
		if err := s.meta.QueueSweep(ctx, &metastore.Sweep{Collector: id, PeerID: p.GetId(), Family: v.EndOfRib.GetFamily(), Before: int64(table(p)), Seq: int64(c.GetSeq())}, true); err != nil { //nolint:gosec // nanoseconds fit until 2262
			return err
		}
		if !sync.done(p, v.EndOfRib.GetFamily()) {
			return nil
		}
		return s.meta.PeerSynced(ctx, id, p.GetId(), int64(p.GetSessionId()), at) //nolint:gosec // nanoseconds fit until 2262
	}
	return nil
}

// withdraw takes back all routes of a session that ended, as of a time.
func (s *Server) withdraw(ctx context.Context, id string, p *pb.Peer, ended, seq uint64) error {
	if err := s.meta.QueueSweep(ctx, &metastore.Sweep{Collector: id, PeerID: p.GetId(), Before: int64(table(p)) + 1, Seq: int64(ended)}, false); err != nil { //nolint:gosec // nanoseconds fit until 2262
		return err
	}
	return s.routes.SaveSizes(ctx, id, seq, []routestore.Size{{PeerID: p.GetId()}})
}

// table names the table that a session goes on with, or its own.
func table(p *pb.Peer) uint64 { return cmp.Or(p.GetTableId(), p.GetSessionId()) }

// NamesTTL is how long a server may keep giving routes the name that a router
// had before.
const NamesTTL = 3 * time.Second

type givenNames struct {
	names map[string]string
	at    time.Time
}

// names returns what people call routers, by address.
func (s *Server) names(ctx context.Context) (map[string]string, error) {
	if g := s.given.Load(); g != nil && time.Since(g.at) < NamesTTL {
		return g.names, nil
	}
	at := time.Now()
	names, err := s.meta.GivenNames(ctx)
	if err == nil {
		s.given.Store(&givenNames{names, at})
	}
	return names, err
}

type openTables struct {
	tables map[metastore.Table]bool
	at     time.Time
}

// openTables returns the VRFs that guests may see. It only decides which changes
// their count includes, so it may be as old as the names.
func (s *Server) openTables(ctx context.Context) (map[metastore.Table]bool, error) {
	if o := s.open.Load(); o != nil && time.Since(o.at) < NamesTTL {
		return o.tables, nil
	}
	at := time.Now()
	ts, err := s.meta.PublicTables(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[metastore.Table]bool, len(ts))
	for i := range ts {
		out[ts[i].Table] = true
	}
	s.open.Store(&openTables{out, at})
	return out, nil
}

// StandbyTTL is how long a server may keep treating a peer as on standby
// after it became the speaker.
const StandbyTTL = 3 * time.Second

// standby remembers which of a collector's peers are on standby.
type standby struct {
	peers  map[string]bool
	at     time.Time
	behind time.Time // When the collector was last noted as behind.
}

func (s *standby) refresh(ctx context.Context, m *metastore.Store, collector string) error {
	if time.Since(s.at) < StandbyTTL {
		return nil
	}
	peers, err := m.StandbyPeers(ctx, collector)
	if err != nil {
		return err
	}
	s.peers, s.at = peers, time.Now()
	return nil
}

func (s *standby) elect(ctx context.Context, m *metastore.Store, collector, peer string) error {
	idle, err := m.ElectFor(ctx, collector, peer)
	if err != nil {
		return err
	}
	if idle {
		s.peers[peer] = true
	} else {
		delete(s.peers, peer)
	}
	return nil
}

// syncTracker holds, per session, the families still sending their initial
// table. It lives as long as the stream; the periodic job covers the rest.
type syncTracker map[uint64]map[string]bool

func (t syncTracker) start(p *metastore.Peer) {
	pending := map[string]bool{}
	for _, f := range p.Families {
		pending[f] = true
	}
	t[uint64(p.SessionID)] = pending //nolint:gosec // after 1970
}

// done records an End-of-RIB and reports whether it was the last one.
func (t syncTracker) done(p *pb.Peer, family string) bool {
	pending, ok := t[p.GetSessionId()]
	if !ok {
		return false
	}
	delete(pending, family)
	if len(pending) > 0 {
		return false
	}
	delete(t, p.GetSessionId())
	return true
}

func record(collector string, p *pb.Peer) *metastore.Peer {
	fams := p.GetFamilies()
	if fams == nil {
		fams = []string{}
	}
	return &metastore.Peer{
		Collector: collector, ID: p.GetId(), Source: p.GetSource(), Router: p.GetRouter(), RouterName: p.GetRouterName(),
		Address: p.GetAddress(), ASN: int64(p.GetAsn()), LocalASN: int64(p.GetLocalAsn()), BGPID: p.GetBgpId(),
		VRFRD: p.GetDistinguisher(), VRFName: p.GetVrfName(), Description: p.GetDescription(), Software: p.GetSoftware(), RIB: p.GetRib(), Families: fams, Addresses: p.GetAddresses(), Location: p.GetLocation(),
		SessionID: int64(p.GetSessionId()), TableID: int64(table(p)), //nolint:gosec // nanoseconds fit until 2262
	}
}
