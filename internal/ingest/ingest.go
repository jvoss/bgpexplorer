// Package ingest receives batches from collectors and stores them.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	_ "google.golang.org/grpc/encoding/gzip" // Lets collectors compress.
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

const (
	maxMessageSize = 64 << 20
	heartbeat      = 30 * time.Second
)

// Server implements the collector service.
type Server struct {
	pb.UnimplementedCollectorServiceServer

	routes   *routestore.Store
	meta     *metastore.Store
	log      *slog.Logger
	insecure bool
	beat     time.Duration

	streams         prometheus.Gauge
	batches, stored *prometheus.CounterVec
	rejected        prometheus.Counter
	lag             *prometheus.GaugeVec
}

// New returns a server. With allowInsecure it accepts collectors that present
// no certificate, for development.
func New(routes *routestore.Store, meta *metastore.Store, allowInsecure bool, reg prometheus.Registerer, log *slog.Logger) *Server {
	s := &Server{
		routes: routes, meta: meta, log: log, insecure: allowInsecure, beat: heartbeat,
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

// GRPC wraps the service in a server with limits suited to a few long streams.
func (s *Server) GRPC(creds credentials.TransportCredentials) *grpc.Server {
	g := grpc.NewServer(
		grpc.Creds(creds),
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
	first, err := st.Recv()
	if err != nil {
		return status.Error(codes.InvalidArgument, "expected a hello")
	}
	hello := first.GetHello()
	if hello.GetCollectorId() == "" || hello.GetBootId() == 0 {
		return status.Error(codes.InvalidArgument, "expected a hello")
	}
	id := hello.GetCollectorId()
	remote, err := s.authenticate(ctx, id)
	if err != nil {
		s.log.Warn("refused collector", "collector", id, "remote", remote, "error", err)
		return err
	}
	log := s.log.With("collector", id)
	if err := s.meta.CollectorOnline(ctx, &metastore.Collector{
		ID: id, Location: hello.GetLocation(), Version: hello.GetVersion(), RemoteAddr: remote,
		BootID: int64(hello.GetBootId()), //nolint:gosec // nanoseconds fit until 2262
	}); err != nil {
		log.Error("could not register collector", "error", err)
		return status.Error(codes.Unavailable, "storage is unavailable")
	}
	s.streams.Inc()
	log.Info("collector connected", "remote", remote, "version", hello.GetVersion())
	defer func() {
		s.streams.Dec()
		log.Info("collector disconnected")
		_ = s.meta.CollectorOffline(context.WithoutCancel(ctx), id)
	}()

	hbDone := make(chan struct{})
	defer close(hbDone)
	go s.heartbeat(ctx, id, hbDone)

	if err := st.Send(&pb.StreamResponse{}); err != nil {
		return fmt.Errorf("acknowledge hello: %w", err)
	}
	sync := syncTracker{}
	for {
		req, err := st.Recv()
		if errors.Is(err, io.EOF) || ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("receive batch: %w", err)
		}
		b := req.GetBatch()
		if b.GetSeq() == 0 {
			return status.Error(codes.InvalidArgument, "expected a batch")
		}
		if err := s.store(ctx, id, b, sync, log); err != nil {
			// The collector keeps the batch and sends it again.
			log.Error("could not store batch", "error", err, "seq", b.GetSeq())
			return status.Error(codes.Unavailable, "storage is unavailable")
		}
		if err := st.Send(&pb.StreamResponse{AckBootId: b.GetBootId(), AckSeq: b.GetSeq()}); err != nil {
			return fmt.Errorf("acknowledge batch: %w", err)
		}
	}
}

// authenticate ties the claimed identity to the client certificate.
func (s *Server) authenticate(ctx context.Context, id string) (string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "no peer information")
	}
	remote := p.Addr.String()
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(ti.State.VerifiedChains) == 0 {
		if s.insecure {
			return remote, nil
		}
		return remote, status.Error(codes.Unauthenticated, "a client certificate is required")
	}
	if cn := ti.State.VerifiedChains[0][0].Subject.CommonName; cn != id {
		return remote, status.Errorf(codes.PermissionDenied, "certificate for %q cannot act as %q", cn, id)
	}
	return remote, nil
}

func (s *Server) heartbeat(ctx context.Context, id string, done <-chan struct{}) {
	t := time.NewTicker(s.beat)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if err := s.meta.CollectorSeen(ctx, id); err != nil && ctx.Err() == nil {
				s.log.Warn("could not record heartbeat", "collector", id, "error", err)
			}
		}
	}
}

func (s *Server) store(ctx context.Context, id string, b *pb.Batch, sync syncTracker, log *slog.Logger) error {
	err := s.routes.Insert(ctx, id, b)
	if errors.Is(err, routestore.ErrInvalidBatch) {
		// Retrying cannot help, and refusing would wedge the collector.
		s.rejected.Inc()
		log.Error("dropped an invalid batch", "error", err, "seq", b.GetSeq())
		return nil
	}
	if err != nil {
		return err
	}
	for _, c := range b.GetControls() {
		if err := s.control(ctx, id, c, sync); err != nil {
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

func (s *Server) control(ctx context.Context, id string, c *pb.Control, sync syncTracker) error {
	at := time.Unix(0, int64(c.GetSeq())) //nolint:gosec // nanoseconds fit until 2262
	switch v := c.GetBody().(type) {
	case *pb.Control_PeerUp:
		p := record(id, v.PeerUp.GetPeer())
		p.Since = at
		sync.start(p)
		return s.meta.PeerUp(ctx, p)
	case *pb.Control_PeerDown:
		p := v.PeerDown.GetPeer()
		// Routes first: if the second step fails, the retry repeats both.
		if err := s.routes.Sweep(ctx, id, p.GetId(), "", p.GetSessionId()+1, c.GetSeq()); err != nil {
			return err
		}
		return s.meta.PeerDown(ctx, record(id, p), at, v.PeerDown.GetReason())
	case *pb.Control_EndOfRib:
		// The initial table of this family is complete, so anything left from
		// an earlier session is gone. Other families wait for their own marker
		// or the periodic job.
		p := v.EndOfRib.GetPeer()
		if err := s.routes.Sweep(ctx, id, p.GetId(), v.EndOfRib.GetFamily(), p.GetSessionId(), c.GetSeq()); err != nil {
			return err
		}
		if !sync.done(p, v.EndOfRib.GetFamily()) {
			return nil
		}
		return s.meta.PeerSynced(ctx, id, p.GetId(), int64(p.GetSessionId())) //nolint:gosec // nanoseconds fit until 2262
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
		VRFRD: p.GetDistinguisher(), RIB: p.GetRib(), Families: fams, Addresses: p.GetAddresses(),
		SessionID: int64(p.GetSessionId()), //nolint:gosec // nanoseconds fit until 2262
	}
}
