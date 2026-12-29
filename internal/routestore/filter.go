package routestore

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Match selects how Filter.Prefix is compared.
type Match string

// Prefix match modes.
const (
	MatchExact   Match = "exact"
	MatchLonger  Match = "longer"  // The prefix and everything inside it.
	MatchCovers  Match = "covers"  // The prefix and everything that contains it.
	MatchLongest Match = "longest" // Only the most specific covering prefix, per routing table.
)

// Filter narrows a route query. Zero-valued fields do not restrict.
type Filter struct {
	Families  []string
	Prefix    netip.Prefix
	Match     Match
	NLRI      string
	RD        string
	AnyRD     string // Of the route, or of the VRF that a router reports.
	Collector string
	PeerID    string
	Router    string   // Address or name.
	Peer      string   // As Router, for the neighbor.
	Routers   []string // Any of these addresses.
	RIB       string

	EVPNType     uint8
	MAC          string
	ESI          string
	Label        *uint32
	NextHop      string
	OriginAS     *uint32
	ASNs         []uint32   // All must appear in the path.
	ASPath       string     // Regular expression over the printed path.
	Communities  []string   // All must be present, of any kind.
	RouteTargets []string   // Any may be present.
	MoreTargets  [][]string // Any of each.
	VRFs         []VRF      // All of them.
	Global       bool       // Not in a VRF that a router reports.
	InVRF        bool       // In a VPN, or in such a VRF.
	ExcludeRDs   []string
	Numbers      []Comparison
	Texts        map[string]string // By column: one of TextColumns.
	Present      []string          // Attributes the route must have: keys of Presence.
	Raw          []RawAttribute

	// Skip leaves out views that another collector already covers.
	Skip []View

	// Away are views whose session is down. Destinations says of which
	// destinations nothing else is known.
	Away []View

	// Scope confines the query, whatever the other fields say. Nil does not.
	Scope *Scope

	At time.Time // Zero means now.
}

// Table is the table of a VRF that a router reports over BMP.
type Table struct{ Router, RD string }

// VRF is what tells that a route is in a VRF: one of its route targets, or the
// table that it is in.
type VRF struct {
	Targets []string
	Tables  []Table
}

func (v *VRF) condition(q *query) string {
	either := make([]string, 0, 2)
	if len(v.Targets) > 0 { // On a route of the global table they mean nothing.
		either = append(either, "((rd != '' OR peer_rd != '') AND hasAny(route_targets, ["+q.list(v.Targets)+"]))")
	}
	if len(v.Tables) > 0 {
		either = append(either, inTables(q, v.Tables))
	}
	if len(either) == 0 {
		return "0"
	}
	return "(" + strings.Join(either, " OR ") + ")"
}

// inTables takes as many tables as there are routers, so like in skip they
// travel as one value.
func inTables(q *query, ts []Table) string {
	list := make([]string, len(ts))
	for i, t := range ts {
		list[i] = "(" + literal(t.Router) + ", " + literal(t.RD) + ")"
	}
	return "(toString(router_name), toString(peer_rd)) IN (SELECT (w.1, w.2) FROM (SELECT arrayJoin(" +
		q.arg("Array(Tuple(String, String))", raw("["+strings.Join(list, ",")+"]")) + ") AS w))"
}

// Comparison restricts a number, such as the MED.
type Comparison struct {
	Column string // One of NumberColumns.
	Op     string // =, <, >, <= or >=.
	Value  uint64
}

// RawAttribute asks for an attribute by its type code, and optionally for bytes
// in its value.
type RawAttribute struct {
	Type uint8
	Hex  string
}

// NumberColumns can be compared.
var NumberColumns = map[string]string{"med": "med", "localpref": "local_pref", "aigp": "aigp", "pathlen": "as_path_length", "mobility": "mac_mobility"}

// TextColumns can be searched for a value.
var TextColumns = map[string]string{"aggregator": "aggregator", "originator": "originator_id", "encap": "encapsulation", "rmac": "router_mac", "code": "origin", "gw": "gateway"}

// Presence tells for each attribute with a field of its own how to see that a
// route has it.
var Presence = map[string]string{
	"med": "isNotNull(med)", "localpref": "isNotNull(local_pref)", "aigp": "isNotNull(aigp)", "atomic": "atomic_aggregate = 1", "aggregator": "aggregator != ''",
	"community": "notEmpty(communities)", "large": "notEmpty(large_communities)", "ext": "notEmpty(ext_communities)", "originator": "originator_id != ''",
	"cluster": "notEmpty(cluster_list)", "pmsi": "pmsi_tunnel != ''", "sid": "prefix_sid != ''", "encap": "encapsulation != ''", "mobility": "isNotNull(mac_mobility)",
	"set": "position(as_path_text, '{') > 0", "other": "notEmpty(other_attributes)",
}

// View names what one collector records of one peer.
type View struct{ Collector, PeerID string }

// skip leaves views out.
func skip(q *query, vs []View) string { return "NOT (" + among(q, vs) + ")" }

// among picks views. There can be as many as there are sessions, so they
// travel as one value and not as part of the statement, whose size is limited.
func among(q *query, vs []View) string {
	views := make([]string, len(vs))
	for i, v := range vs {
		views[i] = "(" + literal(v.Collector) + ", " + literal(v.PeerID) + ")"
	}
	list := q.arg("Array(Tuple(String, String))", raw("["+strings.Join(views, ",")+"]"))
	return "(toString(collector), toString(peer_id)) IN (SELECT (w.1, w.2) FROM (SELECT arrayJoin(" + list + ") AS w))"
}

// conditions returns predicates on the route key, and predicates on content.
// The time machine must apply content predicates only after it has picked the
// newest row for each key; otherwise it would find a route by an attribute the
// route no longer had.
func (f *Filter) conditions(q *query) (key, content []string) {
	add := func(conds ...string) { key = append(key, conds...) }
	if len(f.Families) > 0 {
		add("family IN (" + q.list(f.Families) + ")")
	}
	if f.Prefix.IsValid() {
		// Routes without an address are stored at ::/0 and are not defaults.
		add(prefixCondition(q, f.Prefix, f.Match), "family != 'l2vpn-vpls'", "evpn_type != 1", "NOT (evpn_type = 2 AND prefix_len = 0)")
	}
	eq := func(col, v string) {
		if v != "" {
			add(col + " = " + q.str(v))
		}
	}
	eq("nlri", f.NLRI)
	eq("rd", f.RD)
	if f.AnyRD != "" {
		p := q.str(f.AnyRD)
		add("(rd = " + p + " OR peer_rd = " + p + ")")
	}
	if f.Global {
		add("rd = ''", "peer_rd = ''")
	}
	if f.InVRF {
		add("(family IN (" + q.list(vpnFamilies[:3]) + ") OR peer_rd != '')")
	}
	eq("collector", f.Collector)
	eq("peer_id", f.PeerID)
	eq("rib", f.RIB)
	eq("mac", f.MAC) // Part of the EVPN key.
	for _, who := range []string{f.Router, f.Peer} {
		if who == "" {
			continue
		}
		p := q.str(who)
		add("(router = " + p + " OR router_name = " + p + " OR peer_addr = " + p + ")")
	}
	if len(f.Routers) > 0 {
		add("router IN (" + q.list(f.Routers) + ")")
	}
	if f.EVPNType != 0 {
		add("evpn_type = " + q.u32(uint32(f.EVPNType)))
	}
	if len(f.ExcludeRDs) > 0 {
		add("rd NOT IN (" + q.list(f.ExcludeRDs) + ")")
	}

	if len(f.Skip) > 0 {
		add(skip(q, f.Skip))
	}

	has := func(cond string) { content = append(content, cond) }
	if f.Scope != nil {
		has(f.Scope.condition(q))
	}
	if f.ESI != "" {
		has("esi = " + q.str(f.ESI))
	}
	if f.Label != nil {
		has("has(labels, " + q.u32(*f.Label) + ")")
	}
	if f.NextHop != "" {
		has("next_hop = " + q.str(f.NextHop))
	}
	if f.OriginAS != nil {
		has("origin_as = " + q.u32(*f.OriginAS))
	}
	for _, a := range f.ASNs {
		has("has(as_path_asns, " + q.u32(a) + ")")
	}
	if f.ASPath != "" {
		for _, a := range pathNumbers(f.ASPath) {
			has("has(as_path_asns, " + q.u32(a) + ")")
		}
		has("match(as_path, " + q.str(f.ASPath) + ")")
	}
	for _, c := range f.Communities {
		has("has(arrayConcat(communities, large_communities, ext_communities), " + q.str(c) + ")") // As the index has it.
	}
	if len(f.RouteTargets) > 0 {
		has("hasAny(route_targets, [" + q.list(f.RouteTargets) + "])")
	}
	for i := range f.VRFs {
		has(f.VRFs[i].condition(q))
	}
	for _, rts := range f.MoreTargets {
		has("hasAny(route_targets, [" + q.list(rts) + "])")
	}
	for _, c := range f.Numbers {
		has("ifNull(" + NumberColumns[c.Column] + " " + c.Op + " " + q.u64(c.Value) + ", 0)")
	}
	for _, k := range slices.Sorted(maps.Keys(f.Texts)) {
		// An aggregator is an AS number and an address; either one finds it.
		has("has(splitByChar(' ', lower(toString(" + TextColumns[k] + "))), " + q.str(f.Texts[k]) + ")")
	}
	for _, p := range f.Present {
		has(Presence[p])
	}
	for _, r := range f.Raw {
		has(fmt.Sprintf("arrayExists(x -> startsWith(x, %s) AND position(x, %s, position(x, ': 0x') + 4) > 0, other_attributes)", q.str(fmt.Sprintf("type %d [", r.Type)), q.str(r.Hex)))
	}
	return key, content
}

func prefixCondition(q *query, p netip.Prefix, m Match) string {
	p = p.Masked()
	ip := func(a netip.Addr) string { return "toIPv6(" + q.str(mapped(a).String()) + ")" }
	bits := func(n int) string { return q.arg("UInt8", n) }
	switch m {
	case MatchLonger:
		c := fmt.Sprintf("(prefix_addr BETWEEN %s AND %s AND prefix_len >= %s", ip(p.Addr()), ip(lastAddr(p)), bits(p.Bits()))
		if p.Addr().Is6() && p.Overlaps(mappedV4) {
			// IPv4 is stored as mapped IPv6, but it is no part of an IPv6 range.
			// No IPv6 prefix this short starts in there.
			c += fmt.Sprintf(" AND NOT (prefix_addr BETWEEN %s AND %s AND prefix_len <= 32)", ip(mappedV4.Addr()), ip(lastAddr(mappedV4)))
		}
		return c + ")"
	case MatchCovers, MatchLongest:
		// Enumerating the at most 129 candidates turns containment into
		// primary key lookups.
		c := make([]string, 0, p.Bits()+1)
		for n := range p.Bits() + 1 {
			c = append(c, "("+ip(netip.PrefixFrom(p.Addr(), n).Masked().Addr())+", "+bits(n)+")")
		}
		return "(prefix_addr, prefix_len) IN (" + strings.Join(c, ", ") + ")"
	default:
		return "(prefix_addr = " + ip(p.Addr()) + " AND prefix_len = " + bits(p.Bits()) + ")"
	}
}

var mappedV4 = netip.MustParsePrefix("::ffff:0:0/96")

func mapped(a netip.Addr) netip.Addr { return netip.AddrFrom16(a.As16()) }

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

func where(conds []string) string {
	if len(conds) == 0 {
		return "1"
	}
	return strings.Join(conds, " AND ")
}

// ErrBadCursor reports a cursor this server did not issue.
var ErrBadCursor = errors.New("invalid cursor")

// cursor is the sort key of the last row on a page.
type cursor struct {
	Family    string `json:"f"`
	Addr      string `json:"a"`
	Len       uint8  `json:"l"`
	NLRI      string `json:"n"`
	RD        string `json:"r"`
	Collector string `json:"c"`
	PeerID    string `json:"p"`
	PathID    uint32 `json:"i"`
}

func encodeCursor(r *Route) string {
	b, err := json.Marshal(cursor{r.Family, mapped(r.PrefixAddr).String(), r.PrefixLen, r.NLRI, r.RD, r.Collector, r.PeerID, r.PathID})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (*cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, ErrBadCursor
	}
	c := &cursor{}
	if json.Unmarshal(b, c) != nil {
		return nil, ErrBadCursor
	}
	if _, err := netip.ParseAddr(c.Addr); err != nil {
		return nil, ErrBadCursor
	}
	return c, nil
}

const sortKey = "family, prefix_addr, prefix_len, nlri, rd, collector, peer_id, path_id"

func (c *cursor) condition(q *query) string {
	return fmt.Sprintf("(%s) > (%s, toIPv6(%s), %s, %s, %s, %s, %s, %s)", sortKey,
		q.str(c.Family), q.str(c.Addr), q.arg("UInt8", c.Len), q.str(c.NLRI), q.str(c.RD), q.str(c.Collector), q.str(c.PeerID), q.u32(c.PathID))
}
