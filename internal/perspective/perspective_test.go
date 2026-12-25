package perspective_test

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

func peer(name, addr string) metastore.Peer {
	return metastore.Peer{Collector: "c1", Source: "bgp", Router: addr, RouterName: name, Address: addr, BGPID: addr, Up: true, LiveCopies: 1}
}

type opt func(*routestore.Route)

func route(name, addr, prefix, nh string, path []uint32, opts ...opt) routestore.Route {
	p := netip.MustParsePrefix(prefix)
	r := routestore.Route{Collector: "c1", Source: "bgp", Router: addr, RouterName: name, PeerAddr: addr, RIB: "adj-in-pre", PeerAS: 65000,
		Family: "ipv4-unicast", PrefixAddr: p.Addr(), PrefixLen: uint8(p.Bits()), Prefix: prefix, NLRI: prefix, NextHop: nh, ASPathASNs: path, ASPathLength: uint16(len(path)), Origin: "igp"}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func bmp(rib, neighbor string, as uint32) opt {
	return func(r *routestore.Route) { r.Source, r.RIB, r.PeerAddr, r.PeerAS = "bmp", rib, neighbor, as }
}

func byName(r perspective.Result) map[string]perspective.View {
	m := map[string]perspective.View{}
	for _, v := range r.Routers {
		m[v.Router] = v
	}
	return m
}

func TestRoutersDisagree(t *testing.T) {
	peers := []metastore.Peer{peer("pe1", "10.0.0.1"), peer("pe2", "10.0.0.2"), peer("p1", "10.0.0.3"), peer("p2", "10.0.0.4"), peer("lost", "10.0.0.5")}
	res := perspective.Build([]routestore.Route{
		route("pe1", "10.0.0.1", "8.8.8.0/24", "10.0.0.1", []uint32{1299, 15169}), // Next hop self.
		route("pe2", "10.0.0.2", "8.8.8.0/24", "10.0.0.2", []uint32{3356, 15169}),
		route("p1", "10.0.0.3", "8.8.8.0/24", "10.0.0.1", []uint32{1299, 15169}),
		route("p1", "10.0.0.3", "8.0.0.0/8", "10.0.0.2", []uint32{3356}), // Covered by the longer match.
		route("p2", "10.0.0.4", "8.0.0.0/8", "10.0.0.2", []uint32{3356}), // Lacks the specific.
	}, peers)
	v := byName(res)
	assert.Equal(t, perspective.Exit{Kind: "neighbor", Router: "pe1", NeighborAS: 1299}, v["p1"].Exit)
	assert.Equal(t, []perspective.Hop{
		{Router: "p1", Basis: perspective.Advertised, Prefix: "8.8.8.0/24", NextHop: "10.0.0.1", Labels: []uint32{}, ASPath: []uint32{1299, 15169}, Paths: 1},
		{Router: "pe1", Basis: perspective.Advertised, Prefix: "8.8.8.0/24", NextHop: "10.0.0.1", Labels: []uint32{}, ASPath: []uint32{1299, 15169}, Paths: 1},
	}, v["p1"].Trail)
	assert.Equal(t, "8.0.0.0/8", v["p2"].Prefix, "each router uses its own longest match")
	assert.Equal(t, "pe2", v["p2"].Exit.Router)
	assert.Equal(t, perspective.Advertised, v["p1"].Basis)
	assert.Equal(t, perspective.NoRoute, v["lost"].Basis)
	assert.Equal(t, "no-route", v["lost"].Exit.Kind)
	assert.Len(t, res.Exits, 3)
	assert.Equal(t, []string{"p1", "pe1"}, res.Exits[0].Routers)
	assert.Equal(t, []string{"lost"}, res.Exits[2].Routers)
}

func TestLocRIBWinsOverGuessing(t *testing.T) {
	path := []uint32{1299, 15169}
	res := perspective.Build([]routestore.Route{
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.1", path, bmp("adj-in-pre", "192.0.2.1", 1299)),
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.5", []uint32{15169}, bmp("adj-in-pre", "192.0.2.5", 15169)),
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.1", path, bmp("loc-rib", "", 65000)),
		route("pe1", "10.0.0.1", "8.8.8.0/24", "10.0.0.1", path, bmp("adj-out-post", "10.0.0.9", 65000)),
		route("pe1", "10.0.0.1", "8.8.8.0/25", "10.0.0.1", path, bmp("adj-out-post", "10.0.0.9", 65000)), // Says nothing about its own choice.
	}, nil)
	v := res.Routers[0]
	assert.Equal(t, perspective.LocRIB, v.Basis)
	assert.Equal(t, "192.0.2.1", v.Selected[0].NextHop, "policy made it pick the longer path")
	assert.Len(t, v.Candidates, 2)
	assert.False(t, v.Candidates[0].Selected, "plain BGP rules would pick the direct path")
	assert.True(t, v.Candidates[1].Selected)
	assert.Equal(t, []string{"10.0.0.9"}, v.AdvertisedTo)
	assert.Equal(t, perspective.Exit{Kind: "neighbor", Router: "pe1", NextHop: "192.0.2.1", NeighborAS: 1299}, v.Exit)
}

func TestEstimatePrefersPostPolicy(t *testing.T) {
	res := perspective.Build([]routestore.Route{
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.5", []uint32{15169}, bmp("adj-in-pre", "192.0.2.5", 15169)), // Rejected by policy.
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.1", []uint32{1299, 15169}, bmp("adj-in-post", "192.0.2.1", 1299)),
	}, nil)
	assert.Equal(t, perspective.Estimated, res.Routers[0].Basis)
	assert.Equal(t, uint32(1299), res.Routers[0].Exit.NeighborAS)
	assert.Len(t, res.Routers[0].Candidates, 1)
}

func TestOddEndings(t *testing.T) {
	peers := []metastore.Peer{peer("a", "10.0.0.1"), peer("b", "10.0.0.2"), peer("c", "10.0.0.3"), peer("d", "10.0.0.4"), peer("e", "10.0.0.5"), peer("quiet", "10.0.0.6"), peer("f", "10.0.0.7")}
	v := byName(perspective.Build([]routestore.Route{
		route("a", "10.0.0.1", "20.0.0.0/8", "10.0.0.2", []uint32{1}),
		route("b", "10.0.0.2", "20.0.0.0/8", "10.0.0.1", []uint32{1}),
		route("c", "10.0.0.3", "20.0.0.0/8", "10.0.0.3", nil),
		route("d", "10.0.0.4", "20.0.0.0/8", "10.9.9.9", []uint32{1}),
		route("e", "10.0.0.5", "20.0.0.0/8", "10.0.0.6", []uint32{7}),
		route("f", "10.0.0.7", "20.0.0.0/8", "0.0.0.0", nil, bmp("loc-rib", "", 65000)),
	}, peers))
	assert.Equal(t, perspective.Exit{Kind: "loop", Router: "a"}, v["a"].Exit)
	assert.Equal(t, perspective.Exit{Kind: "local", Router: "c"}, v["c"].Exit)
	assert.Equal(t, perspective.Exit{Kind: "unresolved", Router: "d", NextHop: "10.9.9.9"}, v["d"].Exit)
	assert.Equal(t, perspective.Exit{Kind: "neighbor", Router: "quiet", NeighborAS: 7}, v["e"].Exit)
	assert.Equal(t, "local", v["f"].Exit.Kind)
	assert.Empty(t, perspective.Build(nil, nil).Routers)
}

func TestNextHopsInOtherForms(t *testing.T) {
	pe := peer("pe1", "10.0.0.1")
	pe.Addresses = []string{"2001:db8::1"}
	v := byName(perspective.Build([]routestore.Route{
		route("pe1", "10.0.0.1", "2600::/32", "2001:db8::1", []uint32{1299}),
		route("a", "10.0.0.2", "2600::/32", "2001:db8::1", []uint32{1299}),
		route("b", "10.0.0.3", "2600::/32", "::ffff:10.0.0.1", []uint32{1299}),
	}, []metastore.Peer{pe}))
	assert.Equal(t, "pe1", v["a"].Exit.Router)
	assert.Equal(t, "pe1", v["b"].Exit.Router)
	assert.Equal(t, "neighbor", v["b"].Exit.Kind)
}

func TestPolicyDecidesOverLongerMatches(t *testing.T) {
	refused := route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.6", []uint32{666}, bmp("adj-in-pre", "192.0.2.6", 666))
	for rib, want := range map[string]perspective.Basis{"loc-rib": perspective.LocRIB, "adj-in-post": perspective.Estimated} {
		res := perspective.Build([]routestore.Route{refused, route("pe1", "10.0.0.1", "8.0.0.0/8", "192.0.2.1", []uint32{3356}, bmp(rib, "192.0.2.1", 3356))}, nil)
		assert.Equal(t, want, res.Routers[0].Basis)
		assert.Equal(t, "8.0.0.0/8", res.Routers[0].Prefix, rib)
	}
	// A router that reports its table has no route if the table has none.
	loc := metastore.Peer{Collector: "c1", Source: "bmp", RIB: "loc-rib", Router: "10.0.0.1", RouterName: "pe1", LiveCopies: 1, Synced: true}
	res := perspective.Build([]routestore.Route{refused}, []metastore.Peer{loc})
	assert.Equal(t, perspective.NoRoute, res.Routers[0].Basis)
	assert.True(t, res.Routers[0].Up)
	loc.Synced, loc.Up, loc.LiveCopies = false, true, 0 // Its table is still on the way, and its collector is gone.
	res = perspective.Build([]routestore.Route{refused}, []metastore.Peer{loc})
	assert.Equal(t, perspective.Estimated, res.Routers[0].Basis)
	assert.False(t, res.Routers[0].Up, "nobody watches it")
}

func TestAdditionalPathsAreAnEstimate(t *testing.T) {
	a, b := route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.1", []uint32{1299, 15169}), route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.5", []uint32{3356, 15169})
	b.PathID = 2
	res := perspective.Build([]routestore.Route{a, b}, []metastore.Peer{peer("pe1", "10.0.0.1")})
	assert.Equal(t, perspective.Estimated, res.Routers[0].Basis)
	assert.Len(t, res.Routers[0].Candidates, 2)
}
