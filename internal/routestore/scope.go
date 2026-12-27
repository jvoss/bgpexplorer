package routestore

import (
	"net/netip"
	"slices"
	"strings"
)

// Scope confines a query to what a guest or a limited account may see. No
// search term can widen it.
type Scope struct {
	Global  bool           // Routes of the global table.
	Private bool           // Also private and reserved addresses there.
	Within  []netip.Prefix // Only these ranges there. Empty means all.
	Targets []string       // VPN routes with one of these route targets.
	Tables  []Table        // VRFs that routers report, with the limits of the global table.
}

var (
	globalFamilies = []string{"ipv4-unicast", "ipv6-unicast", "ipv4-labeled", "ipv6-labeled"}
	// The first three hold prefixes.
	vpnFamilies = []string{"vpnv4", "vpnv6", "l2vpn-evpn", "l2vpn-vpls"}
)

// private are blocks that mean something only inside a network.
var private = func() []netip.Prefix {
	blocks := []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/3", "::/8", "fc00::/7", "fe80::/10", "ff00::/8"}
	out := make([]netip.Prefix, 0, len(blocks))
	for _, p := range blocks {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// Allows reports whether p may be looked up in the global table, or in the
// tables that are open like it.
func (l *Scope) Allows(p netip.Prefix) bool {
	inside := func(x netip.Prefix) bool { return x.Bits() <= p.Bits() && x.Contains(p.Addr()) }
	return (l.Global || len(l.Tables) > 0) && (l.Private || !slices.ContainsFunc(private, inside)) && (len(l.Within) == 0 || slices.ContainsFunc(l.Within, inside))
}

// condition uses route targets, which belong to the content of a route.
func (l *Scope) condition(q *query) string {
	q.limited = true
	either := []string{"0"} // An empty scope sees nothing.
	if l.Global || len(l.Tables) > 0 {
		// A VRF that a router reports over BMP has a family like the global
		// table. Only the distinguisher of the peer tells them apart.
		var tables []string
		if l.Global {
			tables = append(tables, "peer_rd = ''")
		}
		if len(l.Tables) > 0 {
			tables = append(tables, "(peer_rd != '' AND "+inTables(q, l.Tables)+")")
		}
		all := []string{"family IN (" + q.list(globalFamilies) + ")", "rd = ''", "(" + strings.Join(tables, " OR ") + ")"}
		for _, p := range private {
			if l.Private {
				break
			}
			all = append(all, "(prefix_len = 0 OR NOT "+prefixCondition(q, p, MatchLonger)+")")
		}
		if len(l.Within) > 0 {
			in := make([]string, 0, 2*len(l.Within))
			for _, p := range l.Within { // Routes that contain a range carry its traffic too.
				in = append(in, prefixCondition(q, p, MatchLonger), prefixCondition(q, p, MatchCovers))
			}
			all = append(all, "("+strings.Join(in, " OR ")+")")
		}
		either = append(either, "("+strings.Join(all, " AND ")+")")
	}
	if len(l.Targets) > 0 {
		either = append(either, "(family IN ("+q.list(vpnFamilies)+") AND hasAny(route_targets, ["+q.list(l.Targets)+"]))")
	}
	return "(" + strings.Join(either, " OR ") + ")"
}
