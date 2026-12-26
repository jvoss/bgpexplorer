// Package perspective answers "how does each router reach this destination?".
//
// What a collector can know depends on how a router reports. In order of
// trust: its Loc-RIB over BMP is the decision itself; a route it advertises
// over BGP is one it selected; its Adj-RIB-In over BMP holds the candidates,
// from which the decision can only be estimated.
package perspective

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"

	"github.com/jvoss/bgpexplorer/internal/bestpath"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Basis says how a router's choice is known.
type Basis string

// Bases, from certain to unknown.
const (
	LocRIB     Basis = "loc-rib"
	Advertised Basis = "advertised"
	Estimated  Basis = "estimated"
	NoRoute    Basis = "none"
)

// Exit kinds.
const (
	ExitNeighbor   = "neighbor"   // Leaves the known network to a neighbor AS.
	ExitLocal      = "local"      // Ends at a router that originates the route.
	ExitUnresolved = "unresolved" // The next hop is inside the AS but no peered router owns it.
	ExitLoop       = "loop"
	ExitNoRoute    = "no-route" // A router on the way has no route, or withholds it.
)

// Exit is where following next hops from router to router ends.
type Exit struct {
	Kind       string `json:"kind" enum:"neighbor,local,unresolved,loop,no-route"`
	Router     string `json:"router,omitempty" doc:"Last peered router on the way"`
	NextHop    string `json:"next_hop,omitempty"`
	NeighborAS uint32 `json:"neighbor_as,omitempty"`
}

// Candidate is a path the router could choose from.
type Candidate struct {
	Route    routestore.Route `json:"route"`
	Verdict  bestpath.Verdict `json:"verdict"`
	Selected bool             `json:"selected"`
	ASPA     string           `json:"aspa,omitempty" enum:"valid,invalid,not-found,unknown" doc:"Whether the AS path agrees with what networks publish about their providers. not-found means that too few of them did"`
	Leakers  []uint32         `json:"leakers,omitempty" doc:"Networks of which one should not have passed the route on, for an invalid path. One if it is certain"`
}

// Hop is one router on the way.
type Hop struct {
	Router        string   `json:"router"`
	Location      string   `json:"location,omitempty"`
	Basis         Basis    `json:"basis" enum:"loc-rib,advertised,estimated,none" doc:"How the choice of this router is known. None means that only the hop before names it"`
	Prefix        string   `json:"prefix" doc:"Route the router matches, which can differ from hop to hop"`
	NextHop       string   `json:"next_hop"`
	Labels        []uint32 `json:"labels" doc:"MPLS labels or VNI that the traffic carries to the next hop"`
	Encapsulation string   `json:"encapsulation,omitempty"`
	ASPath        []uint32 `json:"as_path" doc:"AS path of the route it uses"`
	Paths         int      `json:"paths" doc:"Paths in use. More than one means the traffic is shared, and the trail follows the first"`
}

// View is one router's answer.
type View struct {
	Router       string             `json:"router" doc:"Name"`
	Location     string             `json:"location,omitempty"`
	Addresses    []string           `json:"addresses"`
	Collectors   []string           `json:"collectors"`
	Up           bool               `json:"up" doc:"Whether any session with the router is up now"`
	Basis        Basis              `json:"basis" enum:"loc-rib,advertised,estimated,none" doc:"How the choice is known. Estimated means computed from what the router received"`
	Prefix       string             `json:"prefix,omitempty" doc:"Most specific route this router has"`
	Selected     []routestore.Route `json:"selected" doc:"Paths in use. More than one means multipath"`
	Offers       int                `json:"offers,omitempty" doc:"How many paths the router offers with ADD-PATH, without saying which of them it uses"`
	Candidates   []Candidate        `json:"candidates" doc:"Paths the router received, best first"`
	AdvertisedTo []string           `json:"advertised_to" doc:"Neighbors it passes the route on to, when it reports Adj-RIB-Out"`
	Trail        []Hop              `json:"trail" doc:"Routers from this one to the exit"`
	LearnedVia   []string           `json:"learned_via" doc:"Route reflectors that passed the path on, nearest first, then the router that brought it into the AS"`
	Exit         Exit               `json:"exit"`
}

// Group is a set of routers whose traffic leaves in the same place.
type Group struct {
	Exit    Exit     `json:"exit"`
	Routers []string `json:"routers"`
}

// Result compares every router.
type Result struct {
	Routers []View  `json:"routers"`
	Exits   []Group `json:"exits" doc:"Largest group first. More than one means routers disagree"`
}

// Known leaves out the routers without a route.
func (r *Result) Known() {
	r.keep(func(v *View) bool { return v.Basis != NoRoute })
}

// At narrows the result to the routers at one location.
func (r *Result) At(location string) {
	r.keep(func(v *View) bool { return strings.EqualFold(v.Location, location) })
}

func (r *Result) keep(ok func(*View) bool) {
	r.Routers = slices.DeleteFunc(r.Routers, func(v View) bool { return !ok(&v) })
	here := map[string]bool{}
	for i := range r.Routers {
		here[r.Routers[i].Router] = true
	}
	for i := range r.Exits {
		r.Exits[i].Routers = slices.DeleteFunc(r.Exits[i].Routers, func(n string) bool { return !here[n] })
	}
	r.Exits = slices.DeleteFunc(r.Exits, func(g Group) bool { return len(g.Routers) == 0 })
	slices.SortStableFunc(r.Exits, func(a, b Group) int { return cmp.Compare(len(b.Routers), len(a.Routers)) })
}

type node struct {
	View
	routes []routestore.Route
	owned  map[string]bool
	// decides says that the router reports its Loc-RIB, and filters that it
	// reports what its import policy let through.
	decides, filters bool
}

const maxHops = 16

// Build compares routers. routes must hold every route that covers the
// destination in one routing table; each router then uses its own longest
// match. Peers add routers that have no route and resolve next hops.
func Build(routes []routestore.Route, peers []metastore.Peer) Result {
	return BuildIn(routes, peers, func(p *metastore.Peer) bool { return p.VRFRD == "" })
}

// BuildIn does so for the table of a VRF. in tells which peers show that table.
func BuildIn(routes []routestore.Route, peers []metastore.Peer, in func(*metastore.Peer) bool) Result {
	nodes := map[string]*node{}
	get := func(name, addr, collector string) *node {
		if name == "" {
			name = addr
		}
		n := nodes[name]
		if n == nil {
			n = &node{View: View{Router: name, Addresses: []string{}, Collectors: []string{}, Selected: []routestore.Route{},
				Candidates: []Candidate{}, AdvertisedTo: []string{}, LearnedVia: []string{}, Trail: []Hop{}}, owned: map[string]bool{}}
			nodes[name] = n
		}
		n.Addresses, n.Collectors = include(n.Addresses, addr), include(n.Collectors, collector)
		n.own(addr)
		return n
	}
	for i := range peers {
		p := &peers[i]
		n := get(p.RouterName, p.Router, p.Collector)
		// A session that nobody watches any more says nothing about now.
		n.Up = n.Up || p.LiveCopies > 0
		if p.Synced && in(p) {
			switch p.RIB {
			case "loc-rib":
				n.decides = true
			case "adj-in-post":
				n.filters = true
			}
		}
		n.Location = cmp.Or(n.Location, p.Location)
		for _, a := range p.Addresses {
			n.own(a)
		}
		// These sessions carry the router's own BGP identifier. For a peer a
		// router monitors, the identifier is its neighbor's.
		if p.Source == "bgp" || p.RIB == "loc-rib" {
			n.own(p.BGPID)
		}
	}
	for i := range routes {
		n := get(routes[i].RouterName, routes[i].Router, routes[i].Collector)
		n.routes = append(n.routes, routes[i])
	}
	owners := map[string]*node{}
	for _, k := range sortedKeys(nodes) {
		n := nodes[k]
		n.choose()
		for a := range n.owned {
			if _, taken := owners[a]; !taken {
				owners[a] = n
			}
		}
	}
	res := Result{Routers: []View{}, Exits: []Group{}}
	for _, k := range sortedKeys(nodes) {
		n := nodes[k]
		n.follow(owners)
		n.learn(owners)
		res.Routers = append(res.Routers, n.View)
		i := slices.IndexFunc(res.Exits, func(g Group) bool { return g.Exit == n.Exit })
		if i < 0 {
			i = len(res.Exits)
			res.Exits = append(res.Exits, Group{Exit: n.Exit})
		}
		res.Exits[i].Routers = append(res.Exits[i].Routers, n.Router)
	}
	slices.SortStableFunc(res.Exits, func(a, b Group) int { return cmp.Compare(len(b.Routers), len(a.Routers)) })
	return res
}

func sortedKeys(m map[string]*node) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func include(list []string, v string) []string {
	if v == "" || slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// plain undoes the IPv4-mapped form that VPNv6 and 6PE next hops use.
func plain(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	return a.Unmap().String()
}

func (n *node) own(addr string) {
	if a, err := netip.ParseAddr(addr); err == nil && !a.IsUnspecified() {
		n.owned[a.Unmap().String()] = true
	}
}

// basis tells what a route says about the router's choice. A route that import
// policy may have refused says nothing when there is a view behind the policy.
func (n *node) basis(r *routestore.Route) Basis {
	switch {
	case strings.HasPrefix(r.RIB, "adj-out"):
		return NoRoute
	case r.RIB == "loc-rib":
		return LocRIB
	case n.decides:
		return NoRoute
	case r.Source == "bgp":
		return Advertised
	case r.RIB == "adj-in-post" || !n.filters:
		return Estimated
	}
	return NoRoute
}

// choose works out the router's longest match and which paths it uses.
func (n *node) choose() {
	n.Basis = NoRoute
	for i := range n.routes {
		n.decides = n.decides || n.routes[i].RIB == "loc-rib"
		n.filters = n.filters || n.routes[i].RIB == "adj-in-post"
	}
	longest := -1
	for i := range n.routes {
		if n.basis(&n.routes[i]) != NoRoute {
			longest = max(longest, int(n.routes[i].PrefixLen))
		}
	}
	use := map[Basis][]routestore.Route{}
	var received []routestore.Route // Of these the router chose, if it tells us.
	for i := range n.routes {
		r := n.routes[i]
		if int(r.PrefixLen) != longest {
			continue
		}
		b := n.basis(&r)
		switch {
		case strings.HasPrefix(r.RIB, "adj-out"):
			n.AdvertisedTo = include(n.AdvertisedTo, r.PeerAddr)
		case r.Source == "bmp" && r.RIB != "loc-rib" && (r.RIB == "adj-in-post" || !n.filters):
			received = append(received, r)
		}
		if b != NoRoute {
			use[b] = append(use[b], r)
		}
	}
	for _, b := range []Basis{LocRIB, Advertised, Estimated} {
		if len(use[b]) > 0 {
			n.Basis = b
			break
		}
	}
	if n.Basis == NoRoute {
		return
	}
	chosen := distinct(use[n.Basis])
	verdicts := bestpath.Rank(chosen)
	n.Prefix = chosen[0].Prefix
	if n.Prefix == "" {
		n.Prefix = chosen[0].NLRI
	}
	n.Selected = append(n.Selected, chosen[0])
	if n.Basis == LocRIB {
		n.Selected = chosen // Every entry of the Loc-RIB is in use.
	}
	if n.Basis == Advertised && len(chosen) > 1 {
		n.Basis = Estimated // With ADD-PATH a router tells more than its choice.
		n.Offers = len(chosen)
		received = nil
	}
	// Candidates come from what the router received, if it tells us.
	received = distinct(received)
	if len(received) > 0 {
		verdicts = bestpath.Rank(received)
	} else {
		received = chosen
	}
	for i := range received {
		n.Candidates = append(n.Candidates, Candidate{Route: received[i], Verdict: verdicts[i], Selected: slices.ContainsFunc(n.Selected, func(s routestore.Route) bool {
			return same(&s, &received[i])
		})})
	}
}

// distinct drops paths that another collector recorded as well. Copies are
// left out long before this when both see the router under one address.
func distinct(rs []routestore.Route) []routestore.Route {
	seen, out := map[string]string{}, rs[:0:0]
	for i := range rs {
		k := pathKey(&rs[i]) + "|" + rs[i].NextHop + "|" + rs[i].RIB
		if rs[i].Source == "bmp" {
			k += "|" + rs[i].PeerAddr
		}
		if c, ok := seen[k]; ok && c != rs[i].Collector {
			continue
		}
		seen[k] = rs[i].Collector
		out = append(out, rs[i])
	}
	return out
}

// same matches a selected path with the received path it came from. Policy can
// rewrite most attributes in between, but not these.
func same(a, b *routestore.Route) bool {
	return a.NextHop == b.NextHop && a.ASPath == b.ASPath && a.RD == b.RD
}

// follow walks from next hop to next hop as a packet would.
func (n *node) follow(owners map[string]*node) {
	seen := map[*node]bool{}
	for at := n; ; {
		if at.Basis == NoRoute {
			n.Exit = Exit{Kind: ExitNoRoute, Router: at.Router}
			return
		}
		r := &at.Selected[0]
		n.Trail = append(n.Trail, Hop{at.Router, at.Location, at.Basis, at.Prefix, r.NextHop, nonNil(r.Labels), r.Encapsulation, nonNil(r.ASPathASNs), len(at.Selected)})
		seen[at] = true
		next, known := owners[plain(r.NextHop)]
		switch {
		case !known || next == at:
			n.Exit = leave(at, r, known)
			return
		case seen[next] || len(n.Trail) >= maxHops:
			n.Exit = Exit{Kind: ExitLoop, Router: next.Router}
			return
		case next.Basis == NoRoute:
			// A router does not pass on over iBGP what it learned over iBGP,
			// and an edge router may only tell its reflectors. Its silence is
			// not proof, but the next hop is.
			n.Exit = leave(next, r, true)
			n.Trail = append(n.Trail, Hop{Router: next.Router, Location: next.Location, Basis: NoRoute, Labels: []uint32{}, ASPath: nonNil(r.ASPathASNs)})
			return
		}
		at = next
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// learn reads how the chosen path spread inside the AS. Reflectors add
// themselves in front, and the first one notes where the path came from.
func (n *node) learn(owners map[string]*node) {
	if len(n.Selected) == 0 || n.Selected[0].OriginatorID == "" {
		return
	}
	r := &n.Selected[0]
	for _, id := range append(slices.Clone(r.ClusterList), r.OriginatorID) {
		name := id
		if o := owners[plain(id)]; o != nil {
			name = o.Router
		}
		if name != n.Router {
			n.LearnedVia = include(n.LearnedVia, name)
		}
	}
}

func leave(at *node, r *routestore.Route, atOwner bool) Exit {
	e := Exit{Router: at.Router, NextHop: r.NextHop}
	switch {
	case len(r.ASPathASNs) > 0 && (atOwner || at.external(r)):
		e.Kind, e.NeighborAS = ExitNeighbor, r.ASPathASNs[0]
	case len(r.ASPathASNs) == 0 && (atOwner || selfOriginated(r)):
		e.Kind = ExitLocal
	default:
		e.Kind = ExitUnresolved
	}
	if e.Kind != ExitUnresolved && atOwner {
		e.NextHop = "" // The router's own address says nothing more.
	}
	return e
}

// external reports whether the route came straight from the neighbor AS, so
// that its next hop lies outside. A Loc-RIB does not say where a path was
// learned; the matching received path does.
func (n *node) external(r *routestore.Route) bool {
	if r.Source != "bmp" {
		return false
	}
	if r.PeerAS == r.ASPathASNs[0] {
		return true
	}
	return slices.ContainsFunc(n.Candidates, func(c Candidate) bool { return c.Selected && c.Route.PeerAS == r.ASPathASNs[0] })
}

func selfOriginated(r *routestore.Route) bool {
	a, err := netip.ParseAddr(r.NextHop)
	return err != nil || a.IsUnspecified()
}
