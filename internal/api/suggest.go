package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// Suggestion completes one word of a search.
type Suggestion struct {
	Term string `json:"term" doc:"Replaces the word. Ends in a colon when a value has to follow"`
	Kind string `json:"kind" enum:"key,table,family,vrf,location,router,as"`
	Name string `json:"name"`
	Hint string `json:"hint"`
}

type suggestIn struct {
	Q     string `query:"q" maxLength:"200" doc:"The word being typed, such as vrf:AC. Empty lists the search keys"`
	Limit int    `query:"limit" default:"6" minimum:"1" maximum:"50" doc:"For each kind"`
}

// searchKeys are the ones to offer, the most used first.
var searchKeys = []Suggestion{
	{"vrf:", "key", "vrf:", "Routes inside a VRF"},
	{"location:", "key", "location:", "Every router at a place"},
	{"router:", "key", "router:", "One router"},
	{"table:", "key", "table:", "Internet, all VPNs or EVPN"},
	{"within:", "key", "within:", "Everything inside a prefix"},
	{"covering:", "key", "covering:", "Everything that contains a prefix"},
	{"attr:", "key", "attr:", "Routes that carry an attribute, like attr:med, attr:otc or attr:99"},
	{"med:", "key", "med:", "MED, also with a comparison like med:>100"},
	{"localpref:", "key", "localpref:", "Local preference, also with a comparison"},
	{"pathlen:", "key", "pathlen:", "Length of the AS path, like pathlen:>10"},
	{"aggregator:", "key", "aggregator:", "AS number or address that aggregated the route"},
	{"originator:", "key", "originator:", "Router that injected the route before reflection"},
	{"encap:", "key", "encap:", "Encapsulation, like encap:vxlan"},
	{"origin:", "key", "origin:", "Originated by an AS"},
	{"community:", "key", "community:", "Carries a community"},
	{"rt:", "key", "rt:", "Carries a route target"},
	{"rd:", "key", "rd:", "Has a route distinguisher"},
	{"nh:", "key", "nh:", "Uses a next hop"},
	{"vni:", "key", "vni:", "VXLAN network"},
	{"type:", "key", "type:", "EVPN route type, 5 for IP prefixes"},
	{"path:", "key", "path:", "Regular expression over the AS path"},
	{"family:", "key", "family:", "One address family"},
}

var searchTables = []Suggestion{
	{"table:global", "table", "global", "Internet routes, outside every VPN"},
	{"table:vpn", "table", "vpn", "Every VRF, over VPNv4, VPNv6 and EVPN"},
	{"table:evpn", "table", "evpn", "IP prefixes, hosts and MAC addresses"},
}

// searchTerm writes key:value the way the query language reads it.
func searchTerm(key, value string) string {
	if strings.ContainsAny(value, " \t\"") {
		value = `"` + strings.ReplaceAll(value, `"`, "") + `"`
	}
	return key + ":" + value
}

func (s *Server) suggest(ctx context.Context, in *suggestIn) (*out[list[Suggestion]], error) {
	key, value, chosen := strings.Cut(in.Q, ":")
	key, value = strings.ToLower(key), strings.Trim(value, `"`)
	if !chosen {
		key, value = "", strings.Trim(in.Q, `"`)
	}
	found := []Suggestion{}
	starts := func(from []Suggestion, text func(*Suggestion) string) {
		n := 0
		for i := range from {
			if n < in.Limit && strings.HasPrefix(text(&from[i]), strings.ToLower(value)) {
				found, n = append(found, from[i]), n+1
			}
		}
	}
	if !chosen {
		if value == "" {
			return items(slices.Clone(searchKeys)), nil
		}
		starts(searchKeys, func(x *Suggestion) string { return x.Term })
	}
	if !chosen || key == "table" {
		starts(searchTables, func(x *Suggestion) string { return x.Name })
	}
	if key == "family" {
		for _, f := range bgpdecode.AllFamilies() {
			if strings.Contains(f, strings.ToLower(value)) {
				found = append(found, Suggestion{"family:" + f, "family", f, ""})
			}
		}
	}
	if !chosen && !named(value) {
		return items(found), nil
	}
	if v := scoped(ctx); v != nil {
		return s.suggestLimited(ctx, v, found, key, value, in.Limit)
	}
	if !chosen || key == "vrf" {
		vs, err := s.meta.FindVRFs(ctx, value, "", in.Limit)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		for i := range vs {
			found = append(found, Suggestion{searchTerm("vrf", vs[i].Name), "vrf", vs[i].Name, vs[i].Customer})
		}
		ts, err := s.meta.FindTables(ctx, value, in.Limit)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		for n, i := len(vs), 0; i < len(ts) && n < in.Limit; i++ {
			if !slices.ContainsFunc(vs, func(v metastore.VRF) bool { return strings.EqualFold(v.Name, ts[i].Name) }) {
				found, n = append(found, Suggestion{searchTerm("vrf", ts[i].Name), "vrf", ts[i].Name, "Reported by " + routers(metastore.Place{Routers: ts[i].Routers})}), n+1
			}
		}
	}
	if !chosen || key == "location" {
		ls, err := s.meta.FindLocations(ctx, value, in.Limit)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		for _, l := range ls {
			found = append(found, Suggestion{searchTerm("location", l.Name), "location", l.Name, routers(l)})
		}
	}
	if !chosen || key == "router" {
		rs, err := s.meta.FindRouters(ctx, value, in.Limit)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		for _, r := range rs {
			found = append(found, Suggestion{searchTerm("router", r.Name), "router", r.Name, r.Location})
		}
	}
	if !chosen || key == "origin" || key == "as" {
		as, err := s.meta.FindASNames(ctx, value, in.Limit)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		found = append(found, networks(key, as)...)
	}
	return items(found), nil
}

// suggestLimited completes names that a limited caller may read: the VRFs of
// the rule, the public names of networks, and those of the operator's own. It
// says nothing of routers, places and customers.
func (s *Server) suggestLimited(ctx context.Context, v *scope, found []Suggestion, key, value string, limit int) (*out[list[Suggestion]], error) {
	if key == "" || key == "vrf" {
		names, n := v.names(), 0
		slices.Sort(names)
		for _, name := range names {
			if n < limit && strings.Contains(strings.ToLower(name), strings.ToLower(value)) {
				found, n = append(found, Suggestion{searchTerm("vrf", name), "vrf", name, ""}), n+1
			}
		}
	}
	if key == "" || key == "origin" || key == "as" {
		as, err := s.meta.FindOpenASNames(ctx, value, limit)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		found = append(found, networks(key, as)...)
	}
	return items(found), nil
}

func networks(key string, as []metastore.ASName) []Suggestion {
	out := make([]Suggestion, len(as))
	for i := range as {
		term := fmt.Sprintf("AS%d", as[i].ASN)
		if key == "origin" {
			term = fmt.Sprintf("origin:%d", as[i].ASN)
		}
		out[i] = Suggestion{term, "as", as[i].Name, fmt.Sprintf("AS%d", as[i].ASN)}
	}
	return out
}

func routers(l metastore.Place) string {
	if l.Routers == 1 {
		return "1 router"
	}
	return fmt.Sprintf("%d routers", l.Routers)
}

// named reports whether a bare word can be the start of a name. Addresses and
// numbers mean themselves.
func named(word string) bool {
	return len(word) > 1 && strings.ContainsFunc(word, func(r rune) bool { return r > 'f' || (r > 'F' && r <= 'Z') || r == '-' })
}
