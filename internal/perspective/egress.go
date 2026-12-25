package perspective

import (
	"cmp"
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
	owner, locations := map[string]string{}, map[string]string{}
	claim := func(addr, router string) {
		if a := plain(addr); a != "" && owner[a] == "" {
			owner[a] = router
		}
	}
	for i := range peers {
		p := &peers[i]
		locations[p.RouterName] = cmp.Or(locations[p.RouterName], p.Location)
		claim(p.Router, p.RouterName)
		for _, a := range p.Addresses {
			claim(a, p.RouterName)
		}
		if p.Source == "bgp" || p.RIB == "loc-rib" {
			claim(p.BGPID, p.RouterName)
		}
	}
	// The neighbors that a router monitors sit on its links.
	links := map[string]string{}
	for i := range peers {
		if p := &peers[i]; p.Source == "bmp" && p.ASN != p.LocalASN {
			links[plain(p.Address)] = p.RouterName
		}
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
		case links[hop] != "":
			to = pair{links[hop], true}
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
