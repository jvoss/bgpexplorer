package testdb

import (
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Feed inserts routes at chosen times.
type Feed struct {
	T     *testing.T
	Store *routestore.Store
	Peer  *pb.Peer
	seq   uint64
}

// Option adjusts a route before it is stored.
type Option func(*pb.Route, *pb.Attributes)

// Path sets the AS path.
func Path(text string, asns ...uint32) Option {
	return func(_ *pb.Route, a *pb.Attributes) {
		a.AsPath, a.AsPathAsns, a.AsPathLength = text, asns, uint32(len(asns))
		if len(asns) > 0 {
			a.OriginAs = asns[len(asns)-1]
		}
		for _, x := range asns {
			a.Hash = a.Hash*31 + uint64(x)
		}
	}
}

// Targets sets route targets.
func Targets(rts ...string) Option {
	return func(_ *pb.Route, a *pb.Attributes) { a.RouteTargets = rts }
}

// NextHop sets the next hop.
func NextHop(nh string) Option {
	return func(_ *pb.Route, a *pb.Attributes) { a.NextHop = nh }
}

// MACIP makes the route an EVPN type 2 for a MAC and host address.
func MACIP(mac, ip string, mobility uint32) Option {
	return func(r *pb.Route, a *pb.Attributes) {
		addr := netip.MustParseAddr(ip)
		r.Addr, r.PrefixLen = addr.AsSlice(), uint32(addr.BitLen())
		r.Evpn = &pb.Evpn{RouteType: 2, Mac: mac}
		r.Labels, a.Encapsulation, a.MacMobility = []uint32{10010}, "vxlan", &mobility
	}
}

// Announce stores an announcement.
func (f *Feed) Announce(at time.Time, family, rd, nlri string, opts ...Option) {
	f.T.Helper()
	f.put(at, family, rd, nlri, false, opts...)
}

// Withdraw stores a withdrawal.
func (f *Feed) Withdraw(at time.Time, family, rd, nlri string) {
	f.T.Helper()
	f.put(at, family, rd, nlri, true)
}

func (f *Feed) put(at time.Time, family, rd, nlri string, withdrawn bool, opts ...Option) {
	f.T.Helper()
	f.seq++
	r := &pb.Route{Seq: uint64(at.UnixNano()) + f.seq, Family: family, Rd: rd, Nlri: nlri, Withdrawn: withdrawn}
	if p, err := netip.ParsePrefix(nlri); err == nil {
		r.Addr, r.PrefixLen = p.Addr().AsSlice(), uint32(p.Bits())
	}
	a := &pb.Attributes{Origin: "igp", NextHop: "192.0.2.1"}
	Path("65001 65002", 65001, 65002)(r, a)
	for _, o := range opts {
		o(r, a)
	}
	b := &pb.Batch{BootId: 1, Seq: f.seq, Peers: []*pb.Peer{f.Peer}, Routes: []*pb.Route{r}}
	if !withdrawn {
		b.Attributes = []*pb.Attributes{a}
	}
	require.NoError(f.T, f.Store.Insert(f.T.Context(), "col-1", b, nil))
}

// Sample reports the size of every live table as its collector would, and
// records them.
func Sample(t *testing.T, s *routestore.Store, at time.Time, standby []routestore.View) {
	t.Helper()
	type table struct{ collector, peer, family string }
	routes, after := map[table]uint64{}, ""
	for {
		rs, next, err := s.Routes(t.Context(), &routestore.Filter{}, after, 1000)
		require.NoError(t, err)
		for i := range rs {
			routes[table{rs[i].Collector, rs[i].PeerID, rs[i].Family}]++
			routes[table{rs[i].Collector, rs[i].PeerID, ""}] = 0
		}
		if after = next; after == "" {
			break
		}
	}
	for x, n := range routes {
		require.NoError(t, s.SaveSizes(t.Context(), x.collector, uint64(at.UnixNano()), []routestore.Size{{PeerID: x.peer, Family: x.family, Routes: n}}))
	}
	require.NoError(t, s.SampleCounts(t.Context(), at, standby))
}
