package ingest_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/proto"

	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func keeps(d time.Duration) func(*ingest.Server) {
	return func(s *ingest.Server) { s.HoldRoutes(d) }
}

// fromFile runs a collector the way the program does. It returns where routers
// connect.
func (s *stack) fromFile(id, server, dir string) (addr net.Addr, stop func()) {
	s.t.Helper()
	port, path := freePort(s.t), filepath.Join(s.t.TempDir(), "c.yaml")
	require.NoError(s.t, os.WriteFile(path, fmt.Appendf(nil, `
id: %s
server: {address: %q, ca: %q, cert: %q, key: %q}
spool: {dir: %q}
bgp: {asn: 65000, router_id: 10.0.0.254, listen: ["127.0.0.1:%d"], neighbors: [{name: rr1, address: 127.0.0.71, asn: 65000}]}
`, id, server, s.file("ca.crt"), s.file(id+".crt"), s.file(id+".key"), dir, port), 0o600))
	cfg, err := collector.LoadConfig(path)
	require.NoError(s.t, err)
	cfg.Settle = 0
	_, stop = s.runs(cfg)
	testbgp.Eventually(s.t, "it has its settings", func() bool { x := s.known(id); return x.Connected && x.ConfigState == "applied" })
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, stop
}

// wan is a router with a table of some size.
type wan struct {
	*testbgp.Peer
	s  *stack
	to testbgp.Options
}

const plain = 200 // Routes of one family. Each other kind has one.

func prefix(i int) *bgp.IPAddrPrefix { return v4(fmt.Sprintf("20.%d.%d.0/24", i>>8, i&255)) }

func (s *stack) wan(addr net.Addr, change ...func(*testbgp.Options)) *wan {
	s.t.Helper()
	o := s.to(nil)
	for _, f := range change {
		f(&o)
	}
	w := &wan{Peer: testbgp.Start(s.t, o), s: s, to: o}
	w.to.Collector = addr
	for i := range plain {
		w.Announce(bgp.RF_IPv4_UC, prefix(i), "10.255.0.1", testbgp.Path(65001)...)
	}
	for _, c := range testbgp.Cases() {
		w.Announce(c.Family, c.NLRI, c.NextHop, append(testbgp.Path(65001), c.Attrs...)...)
	}
	w.Connect(w.to)
	testbgp.Eventually(s.t, "the whole table", func() bool { return len(s.live()) == size() })
	return w
}

func size() int { return plain + len(testbgp.Cases()) }

func (w *wan) drop() {
	w.s.t.Helper()
	require.NoError(w.s.t, w.DeletePeer(context.Background(), &api.DeletePeerRequest{Address: "127.0.0.1"}))
}

// change makes one route differ, one new, and drops one of every kind.
func (w *wan) change() {
	for _, c := range testbgp.Cases() {
		w.Withdraw(c.Family, c.NLRI)
	}
	w.Announce(bgp.RF_IPv4_UC, prefix(0), "10.255.0.1", testbgp.Path(65009)...)
	w.Announce(bgp.RF_IPv4_UC, prefix(plain), "10.255.0.1", testbgp.Path(65001)...)
}

func (s *stack) history() []routestore.Route {
	s.t.Helper()
	h, err := s.routes.History(s.t.Context(), &routestore.Filter{}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), 0, 0, 5000)
	require.NoError(s.t, err)
	return h
}

func (s *stack) changed(before int) {
	t := s.t
	t.Helper()
	testbgp.Eventually(t, "the new table", func() bool {
		l := s.live()
		return len(l) == plain+1 && slices.ContainsFunc(l, func(r routestore.Route) bool { return r.NLRI == prefix(0).String() && r.ASPath == "65009" }) &&
			slices.ContainsFunc(l, func(r routestore.Route) bool { return r.NLRI == prefix(plain).String() })
	})
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, s.history(), before+2+len(testbgp.Cases()), "only what differs is stored")
	assert.Len(t, s.live(), plain+1)
	testbgp.Eventually(t, "its size", func() bool { return s.counted() == plain+1 })
}

func TestShortDropStoresOnlyDifferences(t *testing.T) {
	s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
	addr, _ := s.fromFile("edge-1", s.addr, t.TempDir())
	w := s.wan(addr)
	testbgp.Eventually(t, "complete", func() bool { return s.peer().Synced })
	before := s.history()
	require.Len(t, before, size())
	w.drop()
	testbgp.Eventually(t, "the session is down", func() bool { return !s.peer().Up })
	p := s.peer()
	require.NotNil(t, p.HeldSince)
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, s.live(), size(), "its routes stay")
	assert.Equal(t, uint64(size()), s.counted())
	w.change()
	w.Connect(w.to)
	testbgp.Eventually(t, "it is back", func() bool { x := s.peer(); return x.Up && x.Synced })
	assert.Nil(t, s.peer().HeldSince)
	assert.Equal(t, p.TableID, s.peer().TableID)
	s.changed(len(before))
	for _, r := range s.history()[:2+len(testbgp.Cases())] {
		if r.Kind == "withdraw" {
			assert.Zero(t, r.SessionID, "the router dropped it")
		}
	}

	// Once more, to the end of the session for good.
	w.drop()
	testbgp.Eventually(t, "down", func() bool { return !s.peer().Up })
	w.Connect(w.to)
	testbgp.Eventually(t, "back", func() bool { x := s.peer(); return x.Up && x.Synced })
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, s.history(), size()+2+len(testbgp.Cases()), "nothing differs")
	assert.Len(t, s.live(), plain+1)
}

func TestDropThatLasts(t *testing.T) {
	s := newStackOn(t, testdb.Meta(t), keeps(3*time.Second))
	addr, _ := s.fromFile("edge-1", s.addr, t.TempDir())
	w := s.wan(addr)
	at := time.Now()
	w.drop()
	testbgp.Eventually(t, "the session is down", func() bool { return !s.peer().Up })
	assert.Len(t, s.live(), size())
	testbgp.Eventually(t, "all routes are withdrawn", func() bool { return len(s.live()) == 0 })
	assert.Greater(t, time.Since(at), 3*time.Second)
	testbgp.Eventually(t, "not kept", func() bool { return s.peer().HeldSince == nil })
	assert.Zero(t, s.counted())
	h := s.history()
	require.Len(t, h, 2*size())
	for i := range h[:size()] {
		assert.Equal(t, "withdraw", h[i].Kind)
		assert.WithinDuration(t, at, h[i].Time, 2*time.Second, "that is when they went")
	}
	assert.Equal(t, int64(1), s.peer().Flaps)
	w.Connect(w.to)
	testbgp.Eventually(t, "the whole table again", func() bool { return len(s.live()) == size() })
}

func TestDropWhileStorageIsBehind(t *testing.T) {
	s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
	addr, _ := s.fromFile("edge-1", s.addr, t.TempDir())
	w := s.wan(addr)
	testbgp.Eventually(t, "complete", func() bool { return s.peer().Synced })
	before, session := len(s.history()), s.peer().SessionID
	s.srv.Stop()
	w.drop()
	time.Sleep(time.Second)
	w.change()
	w.Connect(w.to)
	time.Sleep(4 * time.Second)
	s.listen(s.addr)
	testbgp.Eventually(t, "the news", func() bool { x := s.peer(); return x.Up && x.SessionID > session })
	s.changed(before)
}

func (s *stack) sweepStale() {
	s.t.Helper()
	require.NoError(s.t, (&jobs.Runner{Routes: s.routes, Meta: s.meta, Stale: time.Millisecond, Log: quiet}).SweepStale(s.t.Context(), time.Now()))
}

func TestCollectorDiesWhileATableIsKept(t *testing.T) {
	for _, back := range []bool{false, true} {
		t.Run(fmt.Sprint("router returns ", back), func(t *testing.T) {
			s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
			spool := t.TempDir()
			addr, stop := s.fromFile("edge-1", s.addr, spool)
			w := s.wan(addr)
			w.drop()
			testbgp.Eventually(t, "the session is down", func() bool { return !s.peer().Up })
			stop()
			assert.Len(t, s.live(), size(), "its last known state")
			addr, _ = s.fromFile("edge-1", s.addr, spool)
			if back {
				w.change()
				w.to.Collector = addr
				w.Connect(w.to)
				testbgp.Eventually(t, "it is back", func() bool { x := s.peer(); return x.Up && x.Synced })
				testbgp.Eventually(t, "the new table", func() bool { return len(s.live()) == plain+1 })
				s.sweepStale()
				time.Sleep(300 * time.Millisecond)
				assert.Len(t, s.live(), plain+1)
				return
			}
			testbgp.Eventually(t, "nobody vouches for them", func() bool { s.sweepStale(); return len(s.live()) == 0 })
			assert.Nil(t, s.peer().HeldSince)
			assert.Zero(t, s.counted())
			assert.Equal(t, int64(1), s.peer().Flaps, "it went down once")
		})
	}
}

func TestNoEndOfRIBKeepsTheTable(t *testing.T) {
	s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
	addr, _ := s.fromFile("edge-1", s.addr, t.TempDir())
	w := s.wan(addr, func(o *testbgp.Options) { o.NoEndOfRIB = true })
	assert.False(t, s.peer().Synced)
	before := len(s.history())
	w.drop()
	testbgp.Eventually(t, "the session is down", func() bool { return !s.peer().Up })
	w.Connect(w.to)
	testbgp.Eventually(t, "it is back", func() bool { return s.peer().Up })
	time.Sleep(2 * time.Second)
	assert.False(t, s.peer().Synced)
	testbgp.Eventually(t, "the job that cleans up", func() bool { s.sweepStale(); return s.peer().Synced })
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, s.live(), size())
	assert.Len(t, s.history(), before)
}

func TestTwoCollectorsAndAShortDrop(t *testing.T) {
	s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
	require.NoError(t, pki.Issue(s.pki, "edge-2", nil))
	first, _ := s.fromFile("edge-1", s.addr, t.TempDir())
	w := s.wan(first)
	second, _ := s.fromFile("edge-2", s.addr, t.TempDir())
	other := s.to(nil)
	o := testbgp.Start(t, other)
	for i := range plain {
		o.Announce(bgp.RF_IPv4_UC, prefix(i), "10.255.0.1", testbgp.Path(65001)...)
	}
	for _, c := range testbgp.Cases() {
		o.Announce(c.Family, c.NLRI, c.NextHop, append(testbgp.Path(65001), c.Attrs...)...)
	}
	other.Collector = second
	o.Connect(other)
	all := func() (n int) {
		for _, id := range []string{"edge-1", "edge-2"} {
			rs, _, err := s.routes.Routes(t.Context(), &routestore.Filter{Collector: id}, "", 1000)
			require.NoError(t, err)
			n += len(rs)
		}
		return n
	}
	testbgp.Eventually(t, "both have it", func() bool { return all() == 2*size() })
	before := len(s.history())
	assert.Equal(t, size(), before, "one of them writes history")
	down := func() bool {
		ps, err := s.meta.Peers(t.Context())
		require.NoError(t, err)
		return len(ps) == 2 && !ps[0].Up
	}
	w.drop()
	testbgp.Eventually(t, "one session is down", down)
	w.change()
	w.Connect(w.to)
	testbgp.Eventually(t, "it is back", func() bool { return !down() })
	testbgp.Eventually(t, "its new table", func() bool { return all() == size()+plain+1 })
	for _, r := range s.history()[:len(s.history())-before] {
		assert.NotEqual(t, "withdraw", r.Kind, "the other one still has it")
	}
}

// older is a server that knows nothing of kept tables. It stands between the
// collector and a present one, and takes out what the older one ignores.
type older struct {
	pb.UnimplementedCollectorServiceServer
	to  grpc.ClientConnInterface
	old atomic.Bool
	cut atomic.Bool
}

func (o *older) Stream(in grpc.BidiStreamingServer[pb.StreamRequest, pb.StreamResponse]) error {
	if o.cut.Load() {
		return context.Canceled
	}
	ctx, stop := context.WithCancel(in.Context())
	defer stop()
	out, err := pb.NewCollectorServiceClient(o.to).Stream(ctx)
	if err != nil {
		return err
	}
	ends := make(chan error, 3)
	go func() {
		for {
			m, err := in.Recv()
			if err == nil {
				if b := m.GetBatch(); b != nil && o.old.Load() {
					plainBatch(b)
				}
				err = out.Send(m)
			}
			if err != nil {
				ends <- err
				return
			}
		}
	}()
	go func() {
		for {
			m, err := out.Recv()
			if err == nil {
				if m.GetConfig() != nil && o.old.Load() {
					m.Config = proto.Clone(m.GetConfig()).(*pb.Config)
					m.Config.HoldRoutes = nil
				}
				err = in.Send(m)
			}
			if err != nil {
				ends <- err
				return
			}
		}
	}()
	go func() {
		for ctx.Err() == nil && !o.cut.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		ends <- context.Canceled
	}()
	return <-ends
}

func plainBatch(b *pb.Batch) {
	for _, p := range b.GetPeers() {
		p.TableId = 0
	}
	b.Controls = slices.DeleteFunc(b.GetControls(), func(c *pb.Control) bool { return c.GetMissing() != nil || c.GetTableLost() != nil })
	for _, c := range b.GetControls() {
		if d := c.GetPeerDown(); d != nil {
			d.Kept = false
		}
		for _, p := range []*pb.Peer{c.GetPeerDown().GetPeer(), c.GetPeerUp().GetPeer(), c.GetEndOfRib().GetPeer()} {
			if p != nil {
				p.TableId = 0
			}
		}
	}
}

// behindOlder has a collector that is connected through a server which can
// become an older one.
func behindOlder(t *testing.T) (*stack, *wan, *older) {
	t.Helper()
	s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
	client, err := pki.ClientTLS(s.file("ca.crt"), s.file("edge-1.crt"), s.file("edge-1.key"), "")
	require.NoError(t, err)
	conn, err := grpc.NewClient(s.addr, grpc.WithTransportCredentials(credentials.NewTLS(client)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	server, err := pki.ServerTLS(s.file("ca.crt"), s.file("server.crt"), s.file("server.key"))
	require.NoError(t, err)
	o, lc := &older{to: conn}, net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	g := grpc.NewServer(grpc.Creds(credentials.NewTLS(server)))
	pb.RegisterCollectorServiceServer(g, o)
	go func() { _ = g.Serve(l) }()
	t.Cleanup(g.Stop)

	addr, _ := s.fromFile("edge-1", l.Addr().String(), t.TempDir())
	return s, s.wan(addr), o
}

func TestOlderServerDuringADrop(t *testing.T) {
	for _, back := range []bool{false, true} {
		t.Run(fmt.Sprint("router returned before ", back), func(t *testing.T) {
			s, w, o := behindOlder(t)
			boot := s.known("edge-1").BootID
			o.cut.Store(true)
			testbgp.Eventually(t, "the server is away", func() bool { return !s.known("edge-1").Connected })
			w.drop()
			time.Sleep(time.Second)
			if back {
				w.Connect(w.to)
				time.Sleep(4 * time.Second)
			}
			o.old.Store(true)
			o.cut.Store(false)
			testbgp.Eventually(t, "it starts anew", func() bool { return s.known("edge-1").BootID > boot })
			if !back {
				w.Connect(w.to)
			}
			boot = s.known("edge-1").BootID
			testbgp.Eventually(t, "the whole table", func() bool {
				x := s.peer()
				return x.Up && x.Synced && x.SessionID > boot && len(s.live()) == size()
			})
			time.Sleep(time.Second)
			assert.Len(t, s.live(), size(), "no route is missing in the end")
		})
	}
}

// An older server does not know that somebody has yet to decide about the routes
// of a table that is kept. If the router never returns, nobody else would.
func TestOlderServerAfterADrop(t *testing.T) {
	s, w, o := behindOlder(t)
	boot := s.known("edge-1").BootID
	w.drop()
	testbgp.Eventually(t, "down", func() bool { return !s.peer().Up })
	time.Sleep(time.Second)
	require.Len(t, s.live(), size(), "they are kept")
	o.old.Store(true)
	o.cut.Store(true)
	testbgp.Eventually(t, "the server is away", func() bool { return !s.known("edge-1").Connected })
	o.cut.Store(false)
	testbgp.Eventually(t, "it starts anew", func() bool { return s.known("edge-1").BootID > boot })
	testbgp.Eventually(t, "they are gone", func() bool { return len(s.live()) == 0 })
}

// A table that turns out to be wrong lasts until the next drop, no longer.
func TestWrongTableIsReplaced(t *testing.T) {
	s := newStackOn(t, testdb.Meta(t), keeps(time.Minute))
	addr, _ := s.fromFile("edge-1", s.addr, t.TempDir())
	w := s.wan(addr)
	again := func() {
		t.Helper()
		session := s.peer().SessionID
		w.drop()
		testbgp.Eventually(t, "down", func() bool { return !s.peer().Up })
		w.Connect(w.to)
		testbgp.Eventually(t, "back", func() bool { x := s.peer(); return x.Up && x.Synced && x.SessionID > session })
	}
	again()
	l := s.live()
	lost := l[slices.IndexFunc(l, func(r routestore.Route) bool { return r.NLRI == prefix(5).String() })]
	p := &pb.Peer{Id: lost.PeerID, SessionId: lost.SessionID}
	require.NoError(t, s.routes.Insert(t.Context(), "edge-1", &pb.Batch{BootId: 1, Seq: 1, Peers: []*pb.Peer{p}, Routes: []*pb.Route{{
		Seq: lost.Seq + 1, Withdrawn: true, Family: lost.Family, Rd: lost.RD, Nlri: lost.NLRI, PathId: lost.PathID, Addr: lost.PrefixAddr.Unmap().AsSlice(), PrefixLen: uint32(lost.PrefixLen)}}}, nil))
	require.Len(t, s.live(), size()-1)
	again()
	assert.Len(t, s.live(), size()-1, "nobody has noticed")
	require.NoError(t, s.meta.TableChecked(t.Context(), &metastore.Peer{Collector: "edge-1", ID: lost.PeerID, SessionID: s.peer().SessionID}, true))
	time.Sleep(time.Second)
	s.srv.Stop() // It learns of it with the next connection, or within a minute.
	s.listen(s.addr)
	testbgp.Eventually(t, "connected", func() bool { return s.known("edge-1").Connected })
	time.Sleep(3 * time.Second)
	table := s.peer().TableID
	again()
	assert.NotEqual(t, table, s.peer().TableID)
	testbgp.Eventually(t, "it is whole again", func() bool { return len(s.live()) == size() })
}
