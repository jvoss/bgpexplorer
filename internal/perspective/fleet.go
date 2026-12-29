package perspective

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Summary is one router's answer in brief. A fleet has hundreds of them.
type Summary struct {
	Router    string    `json:"router"`
	Location  string    `json:"location" doc:"Empty when nobody said where it stands"`
	Up        bool      `json:"up"`
	Basis     Basis     `json:"basis" enum:"loc-rib,advertised,estimated,none"`
	Prefix    string    `json:"prefix,omitempty"`
	Exit      int       `json:"exit" doc:"Index into exits"`
	Path      int       `json:"path" doc:"Index into paths, or -1"`
	NextHop   string    `json:"next_hop,omitempty" doc:"Next hop of its path, which routers with the same path need not share"`
	Clusters  []string  `json:"clusters,omitempty" doc:"Clusters of the route reflectors that passed its path on, the last one first. Routers with the same path need not share them"`
	Via       []string  `json:"via" doc:"Routers passed on the way to the exit, which comes last"`
	Paths     int       `json:"paths" doc:"Paths in use. More than one means multipath"`
	Also      []Use     `json:"also,omitempty" doc:"The other paths in use, when the router shares traffic over several. Via and exit follow the first"`
	Offers    int       `json:"offers,omitempty" doc:"How many paths the router offers with ADD-PATH, without saying which of them it uses. Path is then the likely one"`
	ChangedAt time.Time `json:"changed_at"`
	Trouble   string    `json:"trouble,omitempty" doc:"What is wrong at this router, when something is"`
}

// Use is a path that a router uses besides its first.
type Use struct {
	Path    int    `json:"path" doc:"Index into paths"`
	NextHop string `json:"next_hop"`
}

// Place is where traffic leaves, and how much of the fleet uses it.
type Place struct {
	Exit
	Routers int `json:"routers"`
}

// PathUse is one distinct path and how many routers use it.
type PathUse struct {
	Route   routestore.Route `json:"route" doc:"The path as one of the routers has it"`
	Routers int              `json:"routers" doc:"Routers that use it, also besides others"`
	Exits   []int            `json:"exits" doc:"Indexes into exits"`
}

// Fleet compares every router in brief.
type Fleet struct {
	Routers []Summary `json:"routers"`
	Exits   []Place   `json:"exits" doc:"Most used first. More than one means routers disagree"`
	Paths   []PathUse `json:"paths" doc:"Distinct paths in use, most used first"`
	Answer  Answer    `json:"answer"`
}

// Answer says in words what goes on with a destination.
type Answer struct {
	Headline string  `json:"headline" doc:"How the routers reach it"`
	Points   []Point `json:"points" doc:"What else is worth knowing, the worst first"`
}

// Point is one thing worth knowing.
type Point struct {
	Tone   string `json:"tone" enum:"critical,warning,good,info"`
	Text   string `json:"text"`
	Topic  string `json:"topic,omitempty" enum:"stability,origin" doc:"What the point is about, when it belongs into every summary"`
	Brief  string `json:"brief,omitempty" doc:"The point in a few words. Only with a topic"`
	Detail string `json:"detail,omitempty" doc:"What the brief leaves out, in one line"`
}

func pathKey(r *routestore.Route) string {
	return fmt.Sprint(r.NLRI, r.RD, r.ASPath, r.ASPathASNs, value(r.LocalPref), value(r.MED), r.Origin, r.Communities, r.LargeCommunities, r.ExtCommunities, r.Labels)
}

func value(p *uint32) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatUint(uint64(*p), 10)
}

// Fleet condenses the result to what is needed to compare hundreds of routers.
func (r *Result) Fleet() Fleet {
	f := Fleet{Routers: make([]Summary, 0, len(r.Routers)), Exits: make([]Place, len(r.Exits)), Paths: []PathUse{}}
	exits := map[Exit]int{}
	for i, g := range r.Exits {
		f.Exits[i] = Place{g.Exit, len(g.Routers)}
		exits[g.Exit] = i
	}
	paths := map[string]int{}
	for i := range r.Routers {
		v := &r.Routers[i]
		s := Summary{Router: v.Router, Location: v.Location, Up: v.Up, Basis: v.Basis, Prefix: v.Prefix, Exit: exits[v.Exit], Path: -1, Via: []string{}, Paths: len(v.Selected), Offers: v.Offers}
		for _, h := range v.Trail[min(1, len(v.Trail)):] {
			s.Via = append(s.Via, h.Router)
		}
		for j := range v.Selected {
			if t := v.Selected[j].ChangedAt; t.After(s.ChangedAt) {
				s.ChangedAt = t
			}
		}
		counted := map[int]bool{}
		for j := range v.Selected {
			k := pathKey(&v.Selected[j])
			n, ok := paths[k]
			if !ok {
				n = len(f.Paths)
				paths[k] = n
				f.Paths = append(f.Paths, PathUse{Route: v.Selected[j], Exits: []int{}})
				f.Paths[n].Route.LastKnownSince = nil // That is about one router.
			}
			if !counted[n] {
				counted[n] = true
				f.Paths[n].Routers++
			}
			if j > 0 {
				s.Also = append(s.Also, Use{n, v.Selected[j].NextHop})
				continue
			}
			s.Path, s.NextHop, s.Clusters = n, v.Selected[0].NextHop, v.Selected[0].ClusterList
			if !slices.Contains(f.Paths[n].Exits, s.Exit) {
				f.Paths[n].Exits = append(f.Paths[n].Exits, s.Exit)
			}
		}
		f.Routers = append(f.Routers, s)
	}
	f.sortPaths()
	f.findTrouble()
	return f
}

func (f *Fleet) sortPaths() {
	order := make([]int, len(f.Paths))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(f.Paths[b].Routers, f.Paths[a].Routers) })
	sorted, at := make([]PathUse, len(order)), make([]int, len(order))
	for i, o := range order {
		sorted[i], at[o] = f.Paths[o], i
	}
	f.Paths = sorted
	for i := range f.Routers {
		if p := f.Routers[i].Path; p >= 0 {
			f.Routers[i].Path = at[p]
		}
		for j := range f.Routers[i].Also {
			f.Routers[i].Also[j].Path = at[f.Routers[i].Also[j].Path]
		}
	}
}

// In a small fleet, one router without a route says little.
const minFleet = 8

// findTrouble marks routers whose traffic goes nowhere. Routers that merely
// choose other exits are not marked: with many upstreams that is the design.
func (f *Fleet) findTrouble() {
	routed := 0
	for i := range f.Routers {
		if f.Routers[i].Basis != NoRoute {
			routed++
		}
	}
	for i := range f.Routers {
		r := &f.Routers[i]
		switch kind := f.Exits[r.Exit].Kind; {
		case kind == ExitLoop:
			r.Trouble = "Traffic loops"
		case r.Basis == NoRoute:
			if len(f.Routers) >= minFleet && routed*10 >= len(f.Routers)*9 {
				r.Trouble = fmt.Sprintf("No route, while %d of %d routers have one", routed, len(f.Routers))
			}
		case kind == ExitNoRoute:
			r.Trouble = "Traffic is sent to a router without a route"
		}
	}
}
