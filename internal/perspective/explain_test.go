package perspective_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/jvoss/bgpexplorer/internal/bestpath"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

func label(n uint32) string { return fmt.Sprintf("AS%d", n) }

func TestHeadline(t *testing.T) {
	at := func(kind string, n int) perspective.Place {
		return perspective.Place{Exit: perspective.Exit{Kind: kind, Router: "fra-1", NextHop: "10.0.0.9", NeighborAS: 174}, Routers: n}
	}
	for want, exits := range map[string][]perspective.Place{
		"No router has a route to this destination.":                                                  {at("no-route", 3)},
		"All 3 routers send traffic to AS174 at fra-1.":                                               {at("neighbor", 3)},
		"The only router with a view delivers to fra-1.":                                              {at("local", 1)},
		"The only router with a view does not report a next hop.":                                     {{Exit: perspective.Exit{Kind: "unresolved", Router: "fra-1"}, Routers: 1}},
		"All 2 routers do not report a next hop.":                                                     {{Exit: perspective.Exit{Kind: "unresolved", Router: "fra-1"}, Routers: 2}},
		"2 of 3 routers use next hop 10.0.0.9, which no peered router owns. One router has no route.": {at("unresolved", 2), at("no-route", 1)},
		"1 of 3 routers is caught in a forwarding loop. 2 routers have no route.":                     {at("no-route", 2), at("loop", 1)},
		"5 routers use 2 different exits. The most common is AS174 at fra-1.":                         {at("neighbor", 3), at("local", 2)},
	} {
		f := perspective.Fleet{Exits: exits}
		assert.Equal(t, want, f.Headline(label))
	}
}

func TestCompare(t *testing.T) {
	path := func(hop string, pref uint32, asns ...uint32) routestore.Route {
		return routestore.Route{NextHop: hop, LocalPref: &pref, ASPathASNs: asns, ASPathLength: uint16(len(asns)), PeerAddr: hop}
	}
	view := func(name, prefix string, basis perspective.Basis, others []perspective.Candidate, use ...routestore.Route) *perspective.View {
		v := &perspective.View{Router: name, Prefix: prefix, Basis: basis, Selected: use, Exit: perspective.Exit{Kind: "no-route"}}
		for i := range use {
			v.Exit = perspective.Exit{Kind: "neighbor", Router: name, NeighborAS: use[i].ASPathASNs[0]}
			v.Candidates = append(v.Candidates, perspective.Candidate{Route: use[i], Selected: true})
		}
		v.Candidates = append(v.Candidates, others...)
		return v
	}
	lost := func(r routestore.Route, best bool, why string) []perspective.Candidate {
		return []perspective.Candidate{{Route: r, Verdict: bestpath.Verdict{Best: best, Reason: why}}}
	}
	self := func(v *perspective.View) *perspective.View { v.Addresses = []string{"10.9.0.1"}; return v }
	const p = "20.0.0.0/8"
	x, y, far := path("10.0.0.1", 100, 174, 9), path("10.0.0.2", 100, 3356, 9), path("10.0.0.3", 100, 1299, 5, 9)
	for name, c := range map[string]struct {
		a, b *perspective.View
		want []string
	}{
		"same":          {view("a", p, "loc-rib", nil, x), view("a", p, "loc-rib", nil, x), []string{"to the same place: AS174"}},
		"no route":      {view("a", p, "loc-rib", nil, x), view("b", "", "none", nil), []string{"b at no route", "b has no route. Check"}},
		"specific":      {view("a", p, "loc-rib", nil, x), view("b", "20.0.0.0/9", "loc-rib", nil, y), []string{"a leaves to AS174 at a, b to AS3356 at b", "The most specific prefix always wins"}},
		"turned down":   {view("a", p, "loc-rib", lost(far, false, "Longer AS path (3, best has 2)"), x), view("b", p, "advertised", nil, far), []string{"a also received the path of b and turned it down: longer AS path", "the path of b is the worse one: longer AS path", "b reports only the path it chose"}},
		"other side":    {view("a", p, "advertised", nil, far), view("b", p, "loc-rib", lost(y, false, "x"), x), []string{"b did not receive the path of a", "the path of a is the worse one"}},
		"hot potato":    {view("a", p, "loc-rib", lost(y, true, "Best path"), x), view("b", p, "loc-rib", nil, y), []string{"its own policy or the distance", "after that the nearer exit"}},
		"next hop self": {self(view("a", p, "loc-rib", nil, x)), view("b", p, "loc-rib", lost(path("10.9.0.1", 100, 174, 9), false, "Higher MED (5, best has 1)"), y), []string{"b also received the path of a and turned it down: higher MED"}},
		"onward":        {view("a", p, "loc-rib", nil, x), view("b", p, "loc-rib", nil, x), []string{"Compare the traces"}},
	} {
		got := perspective.Compare(c.a, c.b, label)
		all := got.Headline + "\n" + strings.Join(got.Reasons, "\n")
		for _, w := range c.want {
			assert.Contains(t, all, w, name)
		}
	}
}
