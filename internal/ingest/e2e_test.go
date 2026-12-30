package ingest_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type stack struct {
	t      *testing.T
	routes *routestore.Store
	meta   *metastore.Store
	pki    string
	addr   string
	srv    *grpc.Server
	box    *alert.Box
	halt   context.CancelFunc // Ends what belongs to the last server.
	set    []func(*ingest.Server)
}

func newStack(t *testing.T) *stack {
	t.Helper()
	return newStackOn(t, testdb.Meta(t))
}

func newStackOn(t *testing.T, meta *metastore.Store, set ...func(*ingest.Server)) *stack {
	t.Helper()
	s := &stack{t: t, routes: testdb.Routes(t), meta: meta, pki: t.TempDir(), set: set}
	require.NoError(t, pki.InitCA(s.pki))
	require.NoError(t, pki.Issue(s.pki, "server", []string{"127.0.0.1"}))
	require.NoError(t, pki.Issue(s.pki, "edge-1", nil))
	s.listen("127.0.0.1:0")
	return s
}

func (s *stack) file(n string) string { return filepath.Join(s.pki, n) }

func (s *stack) listen(addr string) {
	s.t.Helper()
	tc, err := pki.ServerTLS(s.file("ca.crt"), s.file("server.crt"), s.file("server.key"))
	require.NoError(s.t, err)
	lc := net.ListenConfig{}
	l, err := lc.Listen(s.t.Context(), "tcp", addr)
	require.NoError(s.t, err)
	s.addr = l.Addr().String()
	is := ingest.New(s.routes, s.meta, live.NewPublisher(s.meta, quiet), false, prometheus.NewRegistry(), quiet)
	is.SetHeartbeat(20 * time.Millisecond)
	for _, f := range s.set {
		f(is)
	}
	hub := live.NewHub(s.meta, quiet)
	if s.halt != nil {
		s.halt()
	}
	ctx, stop := context.WithCancel(context.Background())
	s.halt = stop
	go hub.Run(ctx)
	go func() { // As the leading server does.
		r := &jobs.Runner{Routes: s.routes, Meta: s.meta, Log: quiet}
		for ctx.Err() == nil {
			_ = r.Withdraw(ctx, time.Now())
			time.Sleep(20 * time.Millisecond)
		}
	}()
	s.t.Cleanup(stop)
	box, err := alert.NewBox(strings.Repeat("k", 32))
	require.NoError(s.t, err)
	s.box = box
	is.Manage(hub, box)
	go is.Identify(ctx)
	s.srv = is.GRPC(is.Credentials(tc))
	go func(g *grpc.Server) { _ = g.Serve(l) }(s.srv)
	s.t.Cleanup(s.srv.Stop)
}

const fileNeighbors = `
  neighbors:
    - {name: rr1, address: 127.0.0.71, asn: 65000}`

// collector starts a collector from a YAML file and returns its BGP address.
func (s *stack) collector(spool string) (addr net.Addr, stop func()) {
	return s.collectorWith(spool, fileNeighbors)
}

func (s *stack) collectorWith(spool, neighbors string) (addr net.Addr, stop func()) {
	s.t.Helper()
	port := freePort(s.t)
	path := filepath.Join(s.t.TempDir(), "collector.yaml")
	require.NoError(s.t, os.WriteFile(path, fmt.Appendf(nil, `
id: edge-1
location: Test lab
server: {address: %q, ca: %q, cert: %q, key: %q}
spool: {dir: %q}
metrics: {listen: "127.0.0.1:0"}
bgp:
  asn: 65000
  router_id: 10.0.0.254
  listen: ["127.0.0.1:%d"]%s
bmp:
  listen: "127.0.0.1:0"
  routers: [{name: lab, address: 127.0.0.0/8}]
`, s.addr, s.file("ca.crt"), s.file("edge-1.crt"), s.file("edge-1.key"), spool, port, neighbors), 0o600))
	cfg, err := collector.LoadConfig(path)
	require.NoError(s.t, err)
	cfg.Settle = 0
	ctx, cancel := context.WithCancel(context.Background())
	c, err := collector.New(ctx, cfg, quiet)
	require.NoError(s.t, err)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	require.NoError(s.t, c.Reload(cfg))
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			assert.NoError(s.t, <-done)
		}
	}
	s.t.Cleanup(stop)
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, stop
}

func freePort(t *testing.T) int {
	t.Helper()
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func (s *stack) router(addr net.Addr) *testbgp.Peer {
	s.t.Helper()
	return testbgp.Start(s.t, s.to(addr))
}

// to is how the router connects to a collector.
func (s *stack) to(addr net.Addr) testbgp.Options {
	s.t.Helper()
	var fams []bgp.Family
	for _, n := range bgpdecode.AllFamilies() {
		f, err := bgpdecode.ParseFamily(n)
		require.NoError(s.t, err)
		fams = append(fams, f)
	}
	return testbgp.Options{ASN: 65000, CollectorASN: 65000, RouterID: "10.255.0.1", LocalAddress: "127.0.0.71", Collector: addr, Families: fams}
}

func (s *stack) live() []routestore.Route {
	s.t.Helper()
	rs, _, err := s.routes.Routes(s.t.Context(), &routestore.Filter{}, "", 1000)
	require.NoError(s.t, err)
	return rs
}

func (s *stack) peer() metastore.Peer {
	s.t.Helper()
	ps, err := s.meta.Peers(s.t.Context())
	require.NoError(s.t, err)
	if len(ps) == 0 {
		return metastore.Peer{}
	}
	return ps[0]
}

func v4(s string) *bgp.IPAddrPrefix {
	return testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix(s)))
}

// TestRouterToDatabase drives every route type from a real BGP daemon through
// a collector, mutual TLS and ingest into both databases.
func TestRouterToDatabase(t *testing.T) {
	s := newStack(t)
	spool := t.TempDir()
	addr, stop := s.collector(spool)
	r := s.router(addr)
	cases := testbgp.Cases()
	for _, c := range cases {
		r.Announce(c.Family, c.NLRI, c.NextHop, append(testbgp.Path(65001, 65002), c.Attrs...)...)
	}
	testbgp.Eventually(t, "all routes stored", func() bool { return len(s.live()) == len(cases) })
	byKey := map[string]routestore.Route{}
	for _, x := range s.live() {
		byKey[x.Family+"|"+x.RD+"|"+x.NLRI] = x
	}
	for _, c := range cases {
		name, _ := bgpdecode.FamilyName(c.Family)
		got, ok := byKey[name+"|"+c.WantRD+"|"+c.WantNLRI]
		if assert.True(t, ok, c.Name) {
			assert.Equal(t, c.NextHop, got.NextHop, c.Name)
			assert.Equal(t, "rr1", got.RouterName)
			assert.Equal(t, "edge-1", got.Collector)
			assert.ElementsMatch(t, c.WantLabels, got.Labels, c.Name)
		}
	}
	p := s.peer()
	assert.True(t, p.Up)
	testbgp.Eventually(t, "End-of-RIB for all families", func() bool { return s.peer().Synced })
	assert.Equal(t, uint64(len(cases)), s.counted(), "the collector says how large its tables are")
	cs, err := s.meta.Collectors(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "Test lab", cs[0].Location)

	// Changes made while the server is away arrive when it returns.
	s.srv.Stop()
	r.Withdraw(bgp.RF_IPv4_UC, v4("203.0.113.0/24"))
	r.Announce(bgp.RF_IPv4_UC, v4("198.51.100.0/24"), "10.255.0.1", testbgp.Path(65009)...)
	time.Sleep(time.Second)
	assert.Len(t, s.live(), len(cases))
	s.listen(s.addr)
	testbgp.Eventually(t, "spooled changes stored", func() bool {
		n := uint32(65009)
		c, err := s.routes.Count(t.Context(), &routestore.Filter{OriginAS: &n})
		gone, err2 := s.routes.Count(t.Context(), &routestore.Filter{NLRI: "203.0.113.0/24"})
		return err == nil && err2 == nil && c.Paths == 1 && gone.Paths == 0
	})

	// Stopping the collector is not a network event.
	stop()
	assert.Len(t, s.live(), len(cases))
	assert.True(t, s.peer().Up)

	// After it returns, routes withdrawn in the meantime are swept.
	r.Withdraw(bgp.RF_IPv4_UC, v4("198.51.100.0/24"))
	require.NoError(t, r.DeletePeer(t.Context(), &api.DeletePeerRequest{Address: "127.0.0.1"}))
	old := s.peer().SessionID
	addr, _ = s.collector(spool)
	r2 := s.router(addr)
	r2.Announce(bgp.RF_IPv4_UC, v4("192.0.2.0/24"), "10.255.0.1", testbgp.Path()...)
	testbgp.Eventually(t, "only the new table remains", func() bool {
		l := s.live()
		return s.peer().SessionID > old && len(l) == 1 && l[0].NLRI == "192.0.2.0/24"
	})

	// Losing the router is one.
	require.NoError(t, r2.StopBgp(t.Context(), &api.StopBgpRequest{}))
	testbgp.Eventually(t, "routes withdrawn", func() bool { return len(s.live()) == 0 })
	testbgp.Eventually(t, "peer down", func() bool { return !s.peer().Up })
	assert.Zero(t, s.counted(), "a session that ended has no routes")
	h, err := s.routes.History(t.Context(), &routestore.Filter{NLRI: "192.0.2.0/24"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), 0, 0, 10)
	require.NoError(t, err)
	assert.Equal(t, "withdraw", h[0].Kind)
}

// counted adds up the sizes of all tables, without looking at the routes.
func (s *stack) counted() (n uint64) {
	s.t.Helper()
	at := time.Now()
	require.NoError(s.t, s.routes.SampleCounts(s.t.Context(), at, nil))
	ps, err := s.routes.Sizes(s.t.Context(), routestore.SeriesFilter{From: at.Add(-time.Second), To: at.Add(time.Second), Step: time.Second})
	require.NoError(s.t, err)
	for _, p := range ps {
		n += p.Routes
	}
	return n
}

func (s *stack) dial(cert string) pb.CollectorService_StreamClient {
	s.t.Helper()
	creds := insecure.NewCredentials()
	if cert != "" {
		tc, err := pki.ClientTLS(s.file("ca.crt"), s.file(cert+".crt"), s.file(cert+".key"), "")
		require.NoError(s.t, err)
		creds = credentials.NewTLS(tc)
	}
	conn, err := grpc.NewClient(s.addr, grpc.WithTransportCredentials(creds))
	require.NoError(s.t, err)
	s.t.Cleanup(func() { _ = conn.Close() })
	st, err := pb.NewCollectorServiceClient(conn).Stream(s.t.Context())
	require.NoError(s.t, err)
	return st
}

func hello(id string) *pb.StreamRequest {
	return &pb.StreamRequest{Body: &pb.StreamRequest_Hello{Hello: &pb.Hello{CollectorId: id, BootId: 1}}}
}

// A collector that leaves while the database notes that it came must not stay
// connected on the pages.
func TestCollectorLeavesAtOnce(t *testing.T) {
	dsn := testdb.MetaDSN(t)
	meta, err := metastore.Open(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(meta.Close)
	require.NoError(t, meta.Migrate(t.Context()))
	db, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	// Makes the commit slow, and like a real one, too late to cancel.
	_, err = db.Exec(t.Context(), `CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(1); RETURN NULL; EXCEPTION WHEN query_canceled THEN RETURN NULL; END $$;
		CREATE CONSTRAINT TRIGGER slow AFTER INSERT ON collectors DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION slow()`)
	require.NoError(t, err)
	s := newStackOn(t, meta)
	tc, err := pki.ClientTLS(s.file("ca.crt"), s.file("edge-1.crt"), s.file("edge-1.key"), "")
	require.NoError(t, err)
	conn, err := grpc.NewClient(s.addr, grpc.WithTransportCredentials(credentials.NewTLS(tc)))
	require.NoError(t, err)
	st, err := pb.NewCollectorServiceClient(conn).Stream(t.Context())
	require.NoError(t, err)
	require.NoError(t, st.Send(hello("edge-1")))
	testbgp.Eventually(t, "the commit has begun", func() bool {
		var n int
		err := db.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'").Scan(&n)
		return err == nil && n > 0
	})
	require.NoError(t, conn.Close())
	testbgp.Eventually(t, "it was noted", func() bool { return s.known("edge-1").ID != "" })
	testbgp.Eventually(t, "it is gone", func() bool { return !s.known("edge-1").Connected })
}

// A commit can still count after the server has stopped waiting for it. The
// collector was turned away then, so it must not stay connected on the pages.
func TestSlowRegistrationLeavesNobodyConnected(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprintf("known before: %t", known), func(t *testing.T) {
			dsn := testdb.MetaDSN(t)
			meta, err := metastore.Open(t.Context(), dsn)
			require.NoError(t, err)
			t.Cleanup(meta.Close)
			require.NoError(t, meta.Migrate(t.Context()))
			db, err := pgx.Connect(t.Context(), dsn)
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close(context.Background()) })
			if known {
				require.NoError(t, meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "edge-1", BootID: 1, Stream: "before"}))
				require.NoError(t, meta.CollectorOffline(t.Context(), "edge-1", "before"))
			}
			// Goes on after the server has given up, as a commit does that is
			// too late to cancel.
			_, err = db.Exec(t.Context(), `CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$
				DECLARE finish timestamptz := clock_timestamp() + interval '1 second';
				BEGIN
					WHILE clock_timestamp() < finish LOOP
						BEGIN PERFORM pg_sleep(extract(epoch FROM finish - clock_timestamp()));
						EXCEPTION WHEN query_canceled THEN NULL; END;
					END LOOP;
					RETURN NULL;
				END $$;
				CREATE CONSTRAINT TRIGGER slow AFTER INSERT OR UPDATE ON collectors DEFERRABLE INITIALLY DEFERRED
				FOR EACH ROW WHEN (NEW.connected AND NEW.stream != 'before') EXECUTE FUNCTION slow()`)
			require.NoError(t, err)
			s := newStackOn(t, meta, func(is *ingest.Server) { is.SetRegisterTimeout(200 * time.Millisecond) })
			st := s.dial("edge-1")
			require.NoError(t, st.Send(hello("edge-1")))
			_, err = answer(st)
			require.Equal(t, codes.Unavailable, status.Code(err))
			testbgp.Eventually(t, "the late commit counts", func() bool {
				var n int
				err := db.QueryRow(t.Context(), "SELECT count(*) FROM collectors WHERE id = 'edge-1' AND stream NOT IN ('', 'before')").Scan(&n)
				return err == nil && n > 0
			})
			testbgp.Eventually(t, "it is gone", func() bool { return !s.known("edge-1").Connected })
		})
	}
}

func TestOpenChanges(t *testing.T) {
	route := func(peer uint32, family, rd, prefix string) *pb.Route {
		p := netip.MustParsePrefix(prefix)
		return &pb.Route{Peer: peer, Family: family, Rd: rd, Nlri: prefix, Addr: p.Addr().AsSlice(), PrefixLen: uint32(p.Bits())}
	}
	b := &pb.Batch{Peers: []*pb.Peer{{RouterName: "r1"}, {RouterName: "r1", Distinguisher: "0:5"}, {RouterName: "r1", Distinguisher: "0:6"}, {RouterName: "r2", Distinguisher: "0:5"}},
		Routes: []*pb.Route{
			route(0, "ipv4-unicast", "", "20.0.0.0/8"), route(0, "ipv6-unicast", "", "2a00::/16"), route(0, "ipv4-unicast", "", "10.0.0.0/8"), route(0, "vpnv4", "1:1", "20.0.0.0/8"),
			route(1, "ipv4-unicast", "", "20.0.0.0/8"), route(2, "ipv4-unicast", "", "20.0.0.0/8"), route(3, "ipv4-unicast", "", "20.0.0.0/8"),
		}}
	assert.Equal(t, 2, ingest.OpenChanges(b, nil), "public addresses of the global table")
	assert.Equal(t, 3, ingest.OpenChanges(b, map[metastore.Table]bool{{Router: "r1", RD: "0:5"}: true}), "and of the VRF that is open, on its router")
}

func TestStreamIsProtected(t *testing.T) {
	s := newStack(t)
	code := func(cert string, m *pb.StreamRequest) codes.Code {
		st := s.dial(cert)
		_ = st.Send(m)
		_, err := answer(st)
		return status.Code(err)
	}
	assert.Equal(t, codes.PermissionDenied, code("edge-1", hello("edge-2")), "a certificate speaks only for its own collector")
	assert.Equal(t, codes.InvalidArgument, code("edge-1", hello("")))
	assert.Equal(t, codes.InvalidArgument, code("edge-1", &pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{Seq: 1}}}))
	conn, err := grpc.NewClient(s.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	st, err := pb.NewCollectorServiceClient(conn).Stream(t.Context())
	if err == nil {
		_, err = answer(st)
	}
	assert.Equal(t, codes.Unavailable, status.Code(err), "plaintext is refused")
}

// answer returns the next message that is not a configuration.
func answer(st pb.CollectorService_StreamClient) (*pb.StreamResponse, error) {
	for {
		r, err := st.Recv()
		if r.GetConfig() == nil {
			return r, err
		}
	}
}

func TestCollectorsLearnHowLongToKeepRoutes(t *testing.T) {
	s, revisions := newStack(t), map[string]bool{}
	ask := func(set ...func(*ingest.Server)) *pb.Config {
		s.set = set
		s.srv.Stop()
		s.listen("127.0.0.1:0")
		st := s.dial("edge-1")
		require.NoError(t, st.Send(hello("edge-1")))
		for {
			r, err := st.Recv()
			require.NoError(t, err)
			if c := r.GetConfig(); c != nil {
				revisions[c.GetRevision()] = true
				return c
			}
		}
	}
	keep := func(d time.Duration) func(*ingest.Server) { return func(s *ingest.Server) { s.HoldRoutes(d) } }
	assert.Equal(t, uint32(300), *ask(keep(5 * time.Minute)).HoldRoutes)
	c := ask(keep(0))
	require.NotNil(t, c.HoldRoutes, "a server that knows of it always says so")
	assert.Zero(t, *c.HoldRoutes)
	assert.Nil(t, ask().HoldRoutes)
	assert.Len(t, revisions, 3)
}

func TestInvalidBatchDoesNotWedgeTheStream(t *testing.T) {
	s := newStack(t)
	st := s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err := answer(st)
	require.NoError(t, err)
	for seq, b := range []*pb.Batch{{Routes: []*pb.Route{{Peer: 9}}}, {}} {
		b.BootId, b.Seq = 1, uint64(seq+1)
		require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: b}}))
		ack, err := answer(st)
		require.NoError(t, err)
		assert.Equal(t, uint64(seq+1), ack.GetAckSeq())
	}
	require.NoError(t, st.Send(hello("edge-1")))
	_, err = answer(st)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestStorageOutage(t *testing.T) {
	s := newStack(t)
	st := s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err := answer(st)
	require.NoError(t, err)
	first, err := s.meta.Collectors(t.Context())
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		cs, err := s.meta.Collectors(t.Context())
		return err == nil && cs[0].LastSeen.After(first[0].LastSeen)
	}, 5*time.Second, 10*time.Millisecond, "heartbeats arrive")

	require.NoError(t, s.routes.Close())
	p := &pb.Peer{Id: "p1", SessionId: 1}
	require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{BootId: 1, Seq: 1,
		Peers: []*pb.Peer{p}, Routes: []*pb.Route{{Seq: 1, Withdrawn: true, Family: "vpnv4", Nlri: "x"}}}}}))
	_, err = answer(st)
	assert.Equal(t, codes.Unavailable, status.Code(err), "the batch is not acknowledged, so it will be sent again")
	st = s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err = answer(st)
	require.NoError(t, err)
	require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{BootId: 1, Seq: 1,
		Peers: []*pb.Peer{p}, Routes: []*pb.Route{{Seq: 1, Withdrawn: true, Family: "vpnv4", Nlri: "x"}}}}}))
	_, err = answer(st)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	s.meta.Close()
	st = s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err = answer(st)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

func TestInsecureMode(t *testing.T) {
	s := newStack(t)
	s.srv.Stop()
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s.addr = l.Addr().String()
	s.srv = ingest.New(s.routes, s.meta, live.NewPublisher(s.meta, quiet), true, prometheus.NewRegistry(), quiet).GRPC(insecure.NewCredentials())
	go func() { _ = s.srv.Serve(l) }()
	t.Cleanup(s.srv.Stop)
	st := s.dial("")
	require.NoError(t, st.Send(hello("lab")))
	_, err = answer(st)
	assert.NoError(t, err)
}

// TestRoutersAreManagedOnTheServer changes what a running collector accepts,
// with a real router and without a restart.
func TestRoutersAreManagedOnTheServer(t *testing.T) {
	s := newStack(t)
	ctx, spool := t.Context(), t.TempDir()
	accept := metastore.Neighbor{Protocol: "bgp", Address: "127.0.0.0/8", Enabled: true, Collectors: []string{}, Families: []string{}, Addresses: []string{}}
	addr, stop := s.collectorWith(spool, "")
	state := func() metastore.Collector {
		cs, err := s.meta.Collectors(ctx)
		require.NoError(t, err)
		if len(cs) == 0 {
			return metastore.Collector{}
		}
		return cs[0]
	}
	testbgp.Eventually(t, "the empty configuration is in use", func() bool { return state().Connected && state().ConfigState == "applied" })
	r := s.router(addr)

	saved, err := s.meta.SaveNeighbors(ctx, []metastore.Neighbor{accept}, false)
	require.NoError(t, err)
	r.Announce(bgp.RF_IPv4_UC, v4("198.51.100.0/24"), "10.255.0.1", testbgp.Path(65009)...)
	testbgp.Eventually(t, "a router from the range is accepted", func() bool { return s.peer().Up && len(s.live()) == 1 })
	first := s.peer()
	assert.Empty(t, first.Location, "nobody said where it is, and that is fine")

	approve := func([]metastore.Location) error { return nil }
	require.NoError(t, s.meta.SaveLocations(ctx, []metastore.Location{{Name: "Berlin", Ranges: []string{"127.0.0.0/16"}}}, true, approve))
	testbgp.Eventually(t, "the router has a location", func() bool { return s.peer().Location == "Berlin" })
	assert.Equal(t, first.SessionID, s.peer().SessionID, "and kept its session")

	// What the server said survives a restart without it.
	s.srv.Stop()
	stop()
	addr, stop = s.collectorWith(spool, "")
	defer stop()
	r = s.router(addr)
	r.Announce(bgp.RF_IPv4_UC, v4("198.51.101.0/24"), "10.255.0.1", testbgp.Path(65009)...)
	time.Sleep(time.Second)
	s.listen(s.addr)
	testbgp.Eventually(t, "the restarted collector knew the router", func() bool {
		return s.peer().Up && s.peer().SessionID != first.SessionID && s.peer().Location == "Berlin"
	})

	// A password the router does not have locks it out.
	saved[0].Password, err = s.box.SealText(ingest.PasswordPurpose, "s3cret")
	require.NoError(t, err)
	_, err = s.meta.SaveNeighbors(ctx, saved, false)
	require.NoError(t, err)
	testbgp.Eventually(t, "the session ends", func() bool { return !s.peer().Up })

	// A password that cannot be read changes nothing on the collector.
	saved[0].Password = []byte("garbage that no key opens")
	_, err = s.meta.SaveNeighbors(ctx, saved, false)
	require.NoError(t, err)
	require.NoError(t, s.meta.DeleteNeighbor(ctx, saved[0].ID))
	testbgp.Eventually(t, "the last change is in use", func() bool { return state().ConfigState == "applied" })
	assert.ErrorIs(t, s.meta.DeleteNeighbor(ctx, saved[0].ID), metastore.ErrNotFound)
}

func TestFileWinsOverServer(t *testing.T) {
	s := newStack(t)
	_, err := s.meta.SaveNeighbors(t.Context(), []metastore.Neighbor{
		{Protocol: "bgp", Address: "127.0.0.71", Enabled: true, Collectors: []string{}, Families: []string{}, Addresses: []string{}},
		{Protocol: "bmp", Address: "127.0.0.72", Enabled: true, Collectors: []string{"edge-1"}, Families: []string{}, Addresses: []string{}},
	}, false)
	require.NoError(t, err)
	s.collector(t.TempDir())
	testbgp.Eventually(t, "the collector tells what it left out", func() bool {
		cs, err := s.meta.Collectors(t.Context())
		return err == nil && len(cs) == 1 && cs[0].ConfigState == "problem" && strings.Contains(cs[0].Problem, "already has 127.0.0.71")
	})
}

// Whatever one router says, the others behind the same collector go on.
func TestNewsThatCannotBeStored(t *testing.T) {
	s := newStack(t)
	st := s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err := answer(st)
	require.NoError(t, err)
	up := func(id, name string) *pb.Control {
		return &pb.Control{Seq: uint64(time.Now().UnixNano()), Body: &pb.Control_PeerUp{PeerUp: &pb.PeerUp{Peer: &pb.Peer{Id: id, RouterName: name, SessionId: 1}}}}
	}
	require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{BootId: 1, Seq: 1,
		Controls: []*pb.Control{up("bad", "a\x00b"), up("good", "pe1")}}}}))
	got, err := answer(st)
	require.NoError(t, err)
	assert.EqualValues(t, 1, got.GetAckSeq())
	assert.Equal(t, "good", s.peer().ID)
}

// Routes that arrive after a router was renamed have the new name.
func TestRoutesTakeTheGivenName(t *testing.T) {
	s := newStack(t)
	require.NoError(t, s.meta.NameRouters(t.Context(), []metastore.RouterName{{Router: "10.0.0.1", Name: "ber-pe1"}}))
	st := s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err := answer(st)
	require.NoError(t, err)
	now := uint64(time.Now().UnixNano())
	peer := &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "localhost", SessionId: now, Rib: "adj-in-pre"}
	require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{BootId: 1, Seq: 1,
		Controls: []*pb.Control{{Seq: now, Body: &pb.Control_PeerUp{PeerUp: &pb.PeerUp{Peer: peer}}}},
		Peers:    []*pb.Peer{peer}, Attributes: []*pb.Attributes{{Origin: "igp", NextHop: "192.0.2.1"}},
		Routes: []*pb.Route{{Seq: now + 1, Family: "ipv4-unicast", Nlri: "20.1.0.0/16", Addr: []byte{20, 1, 0, 0}, PrefixLen: 16}},
	}}}))
	_, err = answer(st)
	require.NoError(t, err)
	require.Len(t, s.live(), 1)
	assert.Equal(t, "ber-pe1", s.live()[0].RouterName)
	assert.Equal(t, "ber-pe1", s.peer().RouterName)
	assert.Equal(t, "localhost", s.peer().Reported)
}

func TestWhatARouterSaysOfItself(t *testing.T) {
	s := newStack(t)
	st := s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err := answer(st)
	require.NoError(t, err)
	now := uint64(time.Now().UnixNano())
	peer := &pb.Peer{Id: "p1", Source: "bmp", Router: "10.0.0.1", RouterName: "r1", SessionId: now, Rib: "adj-in-pre", Description: "Transit", Software: "FRRouting 10.4.1"}
	held := uint64(7)
	counts := &pb.TableSizes{Counts: []*pb.RouterCounts{{PeerId: "p1", Counts: []*pb.RouterCount{
		{Kind: "table", Family: "ipv4-unicast", Value: 9, Held: &held}, {Kind: "rejected", Value: 3}}}}}
	require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{BootId: 1, Seq: 1, Controls: []*pb.Control{
		{Seq: now, Body: &pb.Control_PeerUp{PeerUp: &pb.PeerUp{Peer: peer}}},
		{Seq: now + 1, Body: &pb.Control_TableSizes{TableSizes: counts}},
	}}}}))
	_, err = answer(st)
	require.NoError(t, err)
	assert.Equal(t, "Transit", s.peer().Description)
	assert.Equal(t, "FRRouting 10.4.1", s.peer().Software)
	got, err := s.routes.RouterCounts(t.Context(), []routestore.View{{Collector: "edge-1", PeerID: "p1"}})
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "rejected", got[0].Kind)
	assert.Nil(t, got[0].Held)
	assert.Equal(t, uint64(9), got[1].Value)
	assert.Equal(t, &held, got[1].Held)
}

func TestClockAhead(t *testing.T) {
	s := newStack(t)
	refused := func() string {
		cs, err := s.meta.Collectors(t.Context())
		require.NoError(t, err)
		require.Len(t, cs, 1)
		return cs[0].Refused
	}
	ahead := uint64(time.Now().Add(3 * time.Hour).UnixNano())
	st := s.dial("edge-1")
	h := hello("edge-1")
	h.GetHello().BootId = ahead
	require.NoError(t, st.Send(h))
	_, err := answer(st)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, refused(), "3h0m0s ahead")

	st = s.dial("edge-1")
	require.NoError(t, st.Send(hello("edge-1")))
	_, err = answer(st)
	require.NoError(t, err)
	assert.Empty(t, refused())
	require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: &pb.Batch{BootId: 1, Seq: 1,
		Peers: []*pb.Peer{{Id: "p"}}, Routes: []*pb.Route{{Seq: ahead, Withdrawn: true, Family: "vpnv4", Nlri: "x"}}}}}))
	_, err = answer(st)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, refused(), "ahead of the server")
}
