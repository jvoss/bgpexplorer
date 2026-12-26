package perspective_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

func TestRoutersOfOnePathKeepTheirClusters(t *testing.T) {
	peers := []metastore.Peer{peer("a", "10.0.0.1"), peer("b", "10.0.0.2")}
	res := perspective.Build([]routestore.Route{
		route("a", "10.0.0.1", "10.9.0.0/24", "10.0.0.1", nil),
		route("b", "10.0.0.2", "10.9.0.0/24", "10.0.0.1", nil, func(r *routestore.Route) { r.ClusterList = []string{"10.0.0.9"} }),
	}, peers)
	f := res.Fleet()
	require.Len(t, f.Paths, 1)
	for _, r := range f.Routers {
		assert.Equal(t, r.Router == "b", len(r.Clusters) == 1, r.Router)
	}
}

func TestFleet(t *testing.T) {
	const sites, each = 20, 20
	var peers []metastore.Peer
	var routes []routestore.Route
	for s := range sites {
		for n := range each {
			name, addr := fmt.Sprintf("s%c-edge%d", 'a'+s, n), fmt.Sprintf("10.%d.%d.1", s, n)
			p := peer(name, addr)
			p.Location = fmt.Sprintf("s%c", 'a'+s)
			peers = append(peers, p)
			exit, asn := fmt.Sprintf("10.%d.0.1", s%2), uint32(1299+s%2)
			if s == 5 && n == 7 {
				exit, asn = "10.0.0.1", 1299 // Everyone else at the site uses the other exit.
			}
			if s == 6 && n == 3 {
				continue // Lost the route.
			}
			routes = append(routes, route(name, addr, "8.8.8.0/24", exit, []uint32{asn, 15169}, func(r *routestore.Route) { r.ChangedAt = time.Unix(int64(n), 0) }))
		}
	}
	res := perspective.Build(routes, peers)
	f := res.Fleet()
	require.Len(t, f.Routers, sites*each)
	require.Len(t, f.Exits, 3)
	assert.Equal(t, 1299, int(f.Exits[0].NeighborAS))
	assert.Equal(t, 200, f.Exits[0].Routers)
	require.Len(t, f.Paths, 2, "four hundred routers share two paths")
	assert.Equal(t, []int{200, 199}, []int{f.Paths[0].Routers, f.Paths[1].Routers})
	trouble := map[string]string{}
	for i := range f.Routers {
		if r := f.Routers[i]; r.Trouble != "" {
			trouble[r.Router] = r.Trouble
		}
	}
	assert.Equal(t, map[string]string{"sg-edge3": "No route, while 399 of 400 routers have one"}, trouble)
	r := f.Routers[1]
	assert.Equal(t, "sa", r.Location)
	assert.Equal(t, "10.0.0.1", r.NextHop)
	assert.Equal(t, []string{"sa-edge0"}, r.Via)
	assert.Equal(t, time.Unix(1, 0), r.ChangedAt)
}

func TestLocationIsOptional(t *testing.T) {
	var peers []metastore.Peer
	var routes []routestore.Route
	for i := range 20 {
		name, addr, exit := fmt.Sprintf("ams2-edge%d", i), fmt.Sprintf("10.0.0.%d", i+1), "192.0.2.1"
		if i == 7 {
			exit = "192.0.2.2"
		}
		peers = append(peers, peer(name, addr))
		routes = append(routes, route(name, addr, "8.8.8.0/24", exit, []uint32{1299, 15169}))
	}
	peers = append(peers, metastore.Peer{RouterName: "x1", Router: "10.0.0.99", Location: "Berlin"})
	res := perspective.Build(routes, peers)
	f := res.Fleet()
	require.Len(t, f.Routers, 21, "every router is there")
	for _, r := range f.Routers[:20] {
		assert.Empty(t, r.Location, "nothing is made up from the name")
		assert.Empty(t, r.Trouble, "routers without a location have no neighbors to differ from")
	}
	res.At("berlin")
	assert.Len(t, res.Routers, 1)
}

func TestOddTraffic(t *testing.T) {
	peers := []metastore.Peer{peer("a", "10.0.0.1"), peer("b", "10.0.0.2"), peer("c", "10.0.0.3")}
	res := perspective.Build([]routestore.Route{
		route("a", "10.0.0.1", "8.8.8.0/24", "10.0.0.2", []uint32{1, 2}),
		route("b", "10.0.0.2", "8.8.8.0/24", "10.0.0.1", []uint32{1, 2}),
	}, peers)
	f := res.Fleet()
	assert.Equal(t, "Traffic loops", f.Routers[0].Trouble)
	assert.Empty(t, f.Routers[2].Trouble, "three routers have no usual behavior")
}

// Two collectors may see one router under different addresses.
func TestCopiesAreNotMultipath(t *testing.T) {
	r := route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.1", []uint32{1, 2})
	c := r
	c.Collector, c.Router, c.PeerAddr = "c2", "10.9.9.9", "10.9.9.9"
	res := perspective.Build([]routestore.Route{r, c}, nil)
	assert.Len(t, res.Routers[0].Selected, 1)
	assert.Len(t, res.Routers[0].Candidates, 1)
	assert.Equal(t, []string{"c1", "c2"}, res.Routers[0].Collectors)
}

// A router that shares traffic uses all these paths. With ADD-PATH it only offers them.
func TestPathsThatShareTraffic(t *testing.T) {
	loc := bmp("loc-rib", "", 0)
	res := perspective.Build([]routestore.Route{
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.1", []uint32{1, 9}, loc),
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.2", []uint32{1, 9}, loc),
		route("pe1", "10.0.0.1", "8.8.8.0/24", "192.0.2.3", []uint32{2, 9}, loc),
		route("rr1", "10.0.0.2", "8.8.8.0/24", "192.0.2.1", []uint32{1, 9}),
		route("rr1", "10.0.0.2", "8.8.8.0/24", "192.0.2.3", []uint32{2, 9}),
	}, nil)
	f := res.Fleet()
	require.Len(t, f.Paths, 2)
	assert.Equal(t, []int{2, 1}, []int{f.Paths[0].Routers, f.Paths[1].Routers}, "a router counts for each path it uses")
	pe, rr := f.Routers[0], f.Routers[1]
	assert.Equal(t, 3, pe.Paths)
	assert.Equal(t, []perspective.Use{{Path: 0, NextHop: "192.0.2.2"}, {Path: 1, NextHop: "192.0.2.3"}}, pe.Also)
	assert.Zero(t, pe.Offers)
	assert.Equal(t, 1, rr.Paths)
	assert.Empty(t, rr.Also)
	assert.Equal(t, 2, rr.Offers)
	assert.Equal(t, 2, res.Routers[1].Offers)
	assert.Equal(t, perspective.Estimated, rr.Basis)
}

// Several upstreams at one site share the traffic on purpose.
func TestManyUpstreamsAreNoProblem(t *testing.T) {
	var peers []metastore.Peer
	var routes []routestore.Route
	for n := range 12 {
		name, addr := fmt.Sprintf("fra-edge%d", n), fmt.Sprintf("10.1.%d.1", n)
		p := peer(name, addr)
		p.Location = "Frankfurt"
		peers = append(peers, p)
		// One uses its own tier 1, the others the first router's.
		exit, asn := "10.1.0.1", uint32(1299)
		if n == 7 {
			exit, asn = addr, 3356
		}
		routes = append(routes, route(name, addr, "8.8.8.0/24", exit, []uint32{asn, 15169}))
	}
	res := perspective.Build(routes, peers)
	f := res.Fleet()
	require.Len(t, f.Exits, 2)
	for i := range f.Routers {
		assert.Empty(t, f.Routers[i].Trouble)
	}
}
