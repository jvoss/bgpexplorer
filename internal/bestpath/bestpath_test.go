package bestpath_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/jvoss/bgpexplorer/internal/bestpath"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

func p[T any](v T) *T { return &v }

func base(name string) routestore.Route {
	return routestore.Route{RouterName: name, LocalPref: p(uint32(100)), ASPathLength: 2, ASPathASNs: []uint32{65001, 65002},
		Origin: "igp", PeerAddr: "10.0.0.1"}
}

func TestSteps(t *testing.T) {
	cases := map[string]func(worse *routestore.Route){
		"local-preference": func(r *routestore.Route) { r.LocalPref = p(uint32(90)) },
		"as-path-length":   func(r *routestore.Route) { r.ASPathLength = 3 },
		"origin":           func(r *routestore.Route) { r.Origin = "incomplete" },
		"med":              func(r *routestore.Route) { r.MED = p(uint32(5)) },
		"router-id":        func(r *routestore.Route) { r.PeerAddr = "10.0.0.2" },
	}
	for want, worsen := range cases {
		t.Run(want, func(t *testing.T) {
			a, b := base("good"), base("bad")
			worsen(&b)
			paths := []routestore.Route{b, a}
			v := bestpath.Rank(paths)
			assert.Equal(t, "good", paths[0].RouterName)
			assert.True(t, v[0].Best)
			assert.Equal(t, want, v[1].Step)
			assert.NotEmpty(t, v[1].Reason)
		})
	}
}

func TestSpecialSteps(t *testing.T) {
	win := func(better func(*routestore.Route), prep func(*routestore.Route)) string {
		a, b := base("good"), base("bad")
		if prep != nil {
			prep(&a)
			prep(&b)
		}
		better(&a)
		paths := []routestore.Route{b, a}
		v := bestpath.Rank(paths)
		assert.Equal(t, "good", paths[0].RouterName)
		assert.NotEmpty(t, v[1].Reason)
		return v[1].Step
	}
	mac := func(r *routestore.Route) { r.EVPNType = 2 }
	assert.Equal(t, "mac-mobility", win(func(r *routestore.Route) { r.MACMobility = p(uint32(4)) }, mac))
	assert.Equal(t, "mac-mobility", win(func(r *routestore.Route) { r.MACSticky = 1 }, mac))
	assert.Equal(t, "aigp", win(func(r *routestore.Route) { r.AIGP = p(uint64(10)) }, nil))
	origin := func(r *routestore.Route) { r.OriginatorID = "10.9.9.9" }
	assert.Equal(t, "cluster-list", win(func(*routestore.Route) {}, func(r *routestore.Route) {
		origin(r)
		if r.RouterName == "bad" {
			r.ClusterList = []string{"10.0.0.9"}
		}
	}))
	assert.Equal(t, "peer-address", win(func(r *routestore.Route) { r.PeerAddr = "10.0.0.0" }, origin))
	// Missing local preference counts as 100.
	a, b := base("a"), base("b")
	a.LocalPref = nil
	v := bestpath.Rank([]routestore.Route{a, b})
	assert.Equal(t, "equal", v[1].Step)
	assert.Empty(t, bestpath.Rank(nil))
}

// TestMEDOrderIndependence uses the classic case where pairwise comparison
// cycles: A beats B on MED, B beats C and C beats A on router ID.
func TestMEDOrderIndependence(t *testing.T) {
	a, b, c := base("a"), base("b"), base("c")
	a.MED, a.PeerAddr = p(uint32(10)), "10.0.0.3"
	b.MED, b.PeerAddr = p(uint32(20)), "10.0.0.1"
	c.ASPathASNs, c.PeerAddr = []uint32{65009, 65002}, "10.0.0.2"
	perms := [][]routestore.Route{{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}}
	for _, paths := range perms {
		bestpath.Rank(paths)
		assert.Equal(t, "c", paths[0].RouterName)
	}
}
