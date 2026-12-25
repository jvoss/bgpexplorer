package perspective

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Summary is one router's answer in brief. A fleet has hundreds of them.
type Summary struct {
	Router    string    `json:"router"`
	Location  string    `json:"location" doc:"From the collector configuration, or else the start of the router's name"`
	Up        bool      `json:"up"`
	Basis     Basis     `json:"basis" enum:"loc-rib,advertised,estimated,none"`
	Prefix    string    `json:"prefix,omitempty"`
	Exit      int       `json:"exit" doc:"Index into exits"`
	Path      int       `json:"path" doc:"Index into paths, or -1"`
	Via       []string  `json:"via" doc:"Routers passed on the way to the exit, which comes last"`
	Paths     int       `json:"paths" doc:"Paths in use. More than one means multipath"`
	ChangedAt time.Time `json:"changed_at"`
	Odd       string    `json:"odd,omitempty" doc:"Why this router stands out, when it does"`
}

// Place is where traffic leaves, and how much of the fleet uses it.
type Place struct {
	Exit
	Routers int `json:"routers"`
}

// PathUse is one distinct path and how many routers use it.
type PathUse struct {
	Route   routestore.Route `json:"route" doc:"The path as one of the routers has it"`
	Routers int              `json:"routers"`
	Exits   []int            `json:"exits" doc:"Indexes into exits"`
}

// Fleet compares every router in brief.
type Fleet struct {
	Routers []Summary `json:"routers"`
	Exits   []Place   `json:"exits" doc:"Most used first. More than one means routers disagree"`
	Paths   []PathUse `json:"paths" doc:"Distinct paths in use, most used first"`
}

// LocationOf guesses a location from a router name: "ams-edge1" and "ams2" stand in
// ams, and "cr1.ams2.example.net" in ams.
func LocationOf(name string) string {
	first, rest, dotted := strings.Cut(name, ".")
	if dotted && !strings.Contains(first, "-") {
		if second, _, more := strings.Cut(rest, "."); more {
			first = second
		}
	}
	first, _, _ = strings.Cut(first, "-")
	if s := strings.TrimRight(first, "0123456789"); s != "" && !strings.ContainsAny(name, ":") {
		return s
	}
	return ""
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
		s := Summary{Router: v.Router, Location: v.Location, Up: v.Up, Basis: v.Basis, Prefix: v.Prefix, Exit: exits[v.Exit], Path: -1, Via: []string{}, Paths: len(v.Selected)}
		for _, h := range v.Trail[min(1, len(v.Trail)):] {
			s.Via = append(s.Via, h.Router)
		}
		for j := range v.Selected {
			if t := v.Selected[j].ChangedAt; t.After(s.ChangedAt) {
				s.ChangedAt = t
			}
		}
		if len(v.Selected) > 0 {
			k := pathKey(&v.Selected[0])
			n, ok := paths[k]
			if !ok {
				n = len(f.Paths)
				paths[k] = n
				f.Paths = append(f.Paths, PathUse{Route: v.Selected[0], Exits: []int{}})
			}
			s.Path = n
			f.Paths[n].Routers++
			if !slices.Contains(f.Paths[n].Exits, s.Exit) {
				f.Paths[n].Exits = append(f.Paths[n].Exits, s.Exit)
			}
		}
		f.Routers = append(f.Routers, s)
	}
	f.sortPaths()
	f.markOdd()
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
	}
}

// A few routers have no usual behavior to stand out from.
const (
	minLocation = 3
	minFleet    = 8
)

// markOdd finds routers that differ from what nearly all their neighbors do:
// those at the same location for the exit, and the whole fleet for having a route.
func (f *Fleet) markOdd() {
	type tally struct {
		n     int
		exits map[int]int
	}
	sites := map[string]*tally{}
	routed := 0
	for i := range f.Routers {
		r := &f.Routers[i]
		if r.Basis == NoRoute {
			continue
		}
		routed++
		t := sites[r.Location]
		if t == nil {
			t = &tally{exits: map[int]int{}}
			sites[r.Location] = t
		}
		t.n++
		t.exits[r.Exit]++
	}
	for i := range f.Routers {
		r := &f.Routers[i]
		kind := f.Exits[r.Exit].Kind
		t := sites[r.Location]
		switch {
		case kind == ExitLoop:
			r.Odd = "Traffic loops"
		case r.Basis == NoRoute:
			if len(f.Routers) >= minFleet && routed*10 >= len(f.Routers)*9 {
				r.Odd = fmt.Sprintf("No route, while %d of %d routers have one", routed, len(f.Routers))
			}
		case kind == ExitNoRoute:
			r.Odd = "Traffic is sent to a router without a route"
		case r.Location != "" && t.n >= minLocation:
			for e, n := range t.exits {
				if e != r.Exit && n*3 >= t.n*2 {
					r.Odd = fmt.Sprintf("%d of %d routers at %s use another exit", n, t.n, r.Location)
				}
			}
		}
	}
}
