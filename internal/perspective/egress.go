package perspective

import (
	"cmp"
	"maps"
	"slices"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// EgressUse is how much of a router's table leaves through one place.
type EgressUse struct {
	Egress       string `json:"egress" doc:"The router that owns the next hop, or the next hop when none does"`
	Known        bool   `json:"known" doc:"Whether egress names a router"`
	Destinations uint64 `json:"destinations"`
}

// EgressRow says through which routers one router reaches its destinations.
type EgressRow struct {
	Router       string      `json:"router"`
	Location     string      `json:"location" doc:"Empty when nobody said where it stands"`
	Destinations uint64      `json:"destinations"`
	Uses         []EgressUse `json:"uses" doc:"Most used first"`
}

// maxUses bounds the answer for a router that sees hundreds of external next
// hops, such as one at an exchange that does not rewrite them.
const maxUses = 25

// Egress sorts each router's table by the router that traffic goes to. A next
// hop on a router's own link counts as the router itself.
func Egress(uses []routestore.HopUse, peers []metastore.Peer) []EgressRow {
	owner, locations, neighbors := owners(peers), map[string]string{}, links(peers)
	for i := range peers {
		p := &peers[i]
		locations[p.RouterName] = cmp.Or(locations[p.RouterName], p.Location)
	}
	type pair struct {
		egress string
		known  bool
	}
	rows := map[string]map[pair]uint64{}
	for i := range uses {
		u := &uses[i]
		name, hop := cmp.Or(u.RouterName, u.Router), plain(u.NextHop)
		to := pair{hop, false}
		switch {
		case hop == "" || hop == "0.0.0.0" || hop == "::":
			to = pair{name, true}
		case owner[hop] != "":
			to = pair{owner[hop], true}
		case neighbors[hop][name]:
			to = pair{name, true}
		case only(neighbors[hop]) != "":
			to = pair{only(neighbors[hop]), true}
		}
		if rows[name] == nil {
			rows[name] = map[pair]uint64{}
		}
		rows[name][to] += u.Destinations
	}
	out := make([]EgressRow, 0, len(rows))
	for name, to := range rows {
		r := EgressRow{Router: name, Location: locations[name], Uses: make([]EgressUse, 0, len(to))}
		for p, n := range to {
			r.Destinations += n
			r.Uses = append(r.Uses, EgressUse{p.egress, p.known, n})
		}
		slices.SortFunc(r.Uses, func(a, b EgressUse) int {
			return cmp.Or(cmp.Compare(b.Destinations, a.Destinations), cmp.Compare(a.Egress, b.Egress))
		})
		r.Uses = r.Uses[:min(len(r.Uses), maxUses)]
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b EgressRow) int { return cmp.Compare(a.Router, b.Router) })
	return out
}

// EgressShare is how much of the tables of one location, or of one router,
// leaves through each exit.
type EgressShare struct {
	Name         string   `json:"name" doc:"The location or router. Empty for routers without a location"`
	Routers      int      `json:"routers"`
	Destinations uint64   `json:"destinations"`
	Uses         []uint64 `json:"uses" doc:"Destinations through each of the exits, in their order"`
	Others       uint64   `json:"others" doc:"Destinations through all other exits"`
}

// Share returns the part of the destinations that uses one of the exits.
func (e *EgressShare) Share(exit int) float64 {
	return float64(e.Uses[exit]) / float64(max(1, e.Destinations))
}

// Shares are egress rows added up, for the exits that are used most.
type Shares struct {
	Exits   []string      `json:"exits" doc:"Most used first"`
	Others  int           `json:"others" doc:"How many more exits there are"`
	Located bool          `json:"located" doc:"Whether any router has a location"`
	Items   []EgressShare `json:"items"`
	Total   int           `json:"total" doc:"Matches in all"`
}

// Share adds rows up by location, or keeps routers apart.
func Share(rows []EgressRow, byRouter bool, exits int) Shares {
	totals := map[string]uint64{}
	res := Shares{Items: []EgressShare{}}
	for i := range rows {
		res.Located = res.Located || rows[i].Location != ""
		for _, u := range rows[i].Uses {
			totals[u.Egress] += u.Destinations
		}
	}
	res.Exits = slices.SortedFunc(maps.Keys(totals), func(a, b string) int {
		return cmp.Or(cmp.Compare(totals[b], totals[a]), cmp.Compare(a, b))
	})
	res.Others = max(0, len(res.Exits)-exits)
	res.Exits = res.Exits[:min(len(res.Exits), exits)]
	place := make(map[string]int, len(res.Exits))
	for i, e := range res.Exits {
		place[e] = i
	}
	index := map[string]int{}
	for i := range rows {
		r := &rows[i]
		name := r.Location
		if byRouter {
			name = r.Router
		}
		at, ok := index[name]
		if !ok {
			at = len(res.Items)
			index[name] = at
			res.Items = append(res.Items, EgressShare{Name: name, Uses: make([]uint64, len(res.Exits))})
		}
		it := &res.Items[at]
		it.Routers++
		it.Destinations += r.Destinations
		left := r.Destinations // Uses beyond maxUses are not listed, but are part of this.
		for _, u := range r.Uses {
			if p, ok := place[u.Egress]; ok {
				it.Uses[p] += u.Destinations
				left -= u.Destinations
			}
		}
		it.Others += left
	}
	return res
}
