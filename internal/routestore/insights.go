package routestore

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Questions about how the network is connected. They look at the internet table
// that routers use: what they announce over BGP, or their Loc-RIB.

const (
	inUse = "(source = 'bgp' OR rib = 'loc-rib')"

	// inNet is the internet table. Some routers have that in a VRF, which its
	// size tells from those of customers.
	inNet = `rd = '' AND (peer_rd = '' OR (router_name, peer_rd) IN (SELECT DISTINCT router_name, peer_rd FROM rib WHERE peer_rd != ''
		AND (collector, peer_id) IN (SELECT collector, peer_id FROM rib_counts WHERE ts > now() - INTERVAL 1 HOUR AND routes >= 100000
		  AND family IN ('ipv4-unicast', 'ipv6-unicast'))))`
)

// ASNs is a range of AS numbers.
type ASNs struct{ First, Last uint32 }

func oneOf(column string, as []ASNs) string {
	out := append(make([]string, 0, 1+len(as)), "0")
	for _, a := range as {
		out = append(out, fmt.Sprintf("%s BETWEEN %d AND %d", column, a.First, a.Last))
	}
	return "(" + strings.Join(out, " OR ") + ")"
}

// OwnPrefix is a prefix that comes from one of the operator's networks.
type OwnPrefix struct {
	Family  string     `ch:"family"`
	Addr    netip.Addr `ch:"prefix_addr"`
	Len     uint8      `ch:"prefix_len"`
	Origins []uint32   `ch:"origins"`
	Routers uint64     `ch:"routers"`
	Since   time.Time  `ch:"since"`
}

// Prefix returns it in the usual form.
func (o *OwnPrefix) Prefix() netip.Prefix { return netip.PrefixFrom(o.Addr.Unmap(), int(o.Len)) }

// OwnPrefixes lists what the operator's networks announce, in order. A route
// without an AS path was made inside the AS of the router that sent it. Private
// space and what is too specific for the internet are left out. Some keep the
// internet in a VRF. In one, only an AS path tells ours from what customers have.
func (s *Store) OwnPrefixes(ctx context.Context, own []ASNs, limit int) ([]OwnPrefix, error) {
	q := newQuery()
	hidden := make([]string, 0, len(bogons))
	for _, b := range bogons {
		hidden = append(hidden, fmt.Sprintf("(prefix_addr BETWEEN toIPv6('%s') AND toIPv6('%s'))", mapped(b.Addr()), mapped(lastAddr(b))))
	}
	origin := "if(empty(as_path_asns), peer_as, origin_as)"
	return fetch[OwnPrefix](ctx, s, fmt.Sprintf(`SELECT toString(family) AS family, prefix_addr, prefix_len, arraySort(groupUniqArray(20)(%[1]s)) AS origins,
		  uniqExact(router_name) AS routers, min(changed_at) AS since
		FROM rib FINAL WHERE family IN ('ipv4-unicast', 'ipv6-unicast') AND %[2]s AND %[3]s AND prefix_len > 0
		  AND prefix_len <= if(family = 'ipv4-unicast', 24, 48) AND NOT (%[4]s)
		GROUP BY family, prefix_addr, prefix_len ORDER BY family, prefix_addr, prefix_len LIMIT %[5]d`,
		origin, "rd = '' AND (peer_rd = '' OR notEmpty(as_path_asns))", oneOf(origin, own), strings.Join(hidden, " OR "), limit), q)
}

// Exported tells which of the prefixes a router passes on to another network.
// Only routers that report their Adj-RIB-Out over BMP show that.
func (s *Store) Exported(ctx context.Context, prefixes []netip.Prefix, own []ASNs) (map[netip.Prefix]bool, error) {
	out := map[netip.Prefix]bool{}
	for part := range slices.Chunk(prefixes, 1000) {
		q := newQuery()
		in := make([]string, len(part))
		for i, p := range part {
			in[i] = fmt.Sprintf("(toIPv6(%s), %d)", q.str(mapped(p.Addr()).String()), p.Bits())
		}
		rows, err := fetch[struct { // In any VRF, as the internet can be in one.
			Addr netip.Addr `ch:"prefix_addr"`
			Len  uint8      `ch:"prefix_len"`
		}](ctx, s, fmt.Sprintf(`SELECT DISTINCT prefix_addr, prefix_len FROM rib FINAL WHERE family IN ('ipv4-unicast', 'ipv6-unicast') AND %s
			AND rib LIKE 'adj-out%%' AND NOT %s AND (prefix_addr, prefix_len) IN (%s)`, "rd = ''", oneOf("peer_as", own), strings.Join(in, ", ")), q)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[netip.PrefixFrom(r.Addr.Unmap(), int(r.Len))] = true
		}
	}
	return out, nil
}

// NeighborUse is what the network gets from a neighboring one.
type NeighborUse struct {
	ASN          uint32  `ch:"asn" json:"asn"`
	Destinations uint64  `ch:"destinations" json:"destinations" doc:"Destinations with a path through it"`
	Only         uint64  `ch:"only" json:"only" doc:"Destinations for which no path through another neighbor is known"`
	Originated   uint64  `ch:"originated" json:"originated" doc:"Destinations that it announces itself, rather than passing them on"`
	Paths        uint64  `ch:"paths" json:"paths"`
	Routers      uint64  `ch:"routers" json:"routers" doc:"Routers that use it"`
	PathLength   float64 `ch:"path_length" json:"path_length" doc:"Average length of the AS paths"`
}

// NeighborUses ranks the neighboring networks. The operator's own ones in front
// of a path are no neighbors.
func (s *Store) NeighborUses(ctx context.Context, family string, own []ASNs) ([]NeighborUse, error) {
	q := newQuery()
	cond := "family = " + q.str(family) + " AND notEmpty(as_path_asns) AND " + inNet + " AND NOT " + oneOf("first", own)
	first := beyond("as_path_asns", own) + "[1] AS first"
	length := "as_path_length + 1 - arrayFirstIndex(k -> NOT " + oneOf("k", own) + ", as_path_asns)"
	return fetch[NeighborUse](ctx, s, fmt.Sprintf(`SELECT asn, count() AS destinations, countIf(length(asns) = 1) AS only, countIf(has(origins, asn)) AS originated,
		  any(p.paths) AS paths, any(p.routers) AS routers, any(p.path_length) AS path_length
		FROM (SELECT nlri, groupUniqArray(first) AS asns, groupUniqArray(origin_as) AS origins FROM (SELECT nlri, origin_as, %[2]s FROM rib FINAL WHERE %[1]s) GROUP BY nlri) ARRAY JOIN asns AS asn
		LEFT JOIN (SELECT first AS asn, count() AS paths, uniqExact(router_name) AS routers, avg(hops) AS path_length
		           FROM (SELECT router_name, %[2]s, %[3]s AS hops FROM rib FINAL WHERE %[1]s) GROUP BY asn) AS p USING (asn)
		GROUP BY asn ORDER BY destinations DESC, asn LIMIT 1000`, cond, first, length), q)
}

// Loss is what goes away in a what-if question: a router with all its
// addresses, or a network anywhere on the way.
type Loss struct {
	Router string
	Hops   []string // Next hops that lead to it.
	ASN    uint32
}

// Outcome sums up what happens to the destinations of one table.
type Outcome struct {
	Family   string   `ch:"family" json:"family"`
	Affected uint64   `ch:"affected" json:"affected" doc:"Destinations with a path that goes away"`
	Stay     uint64   `ch:"stay" json:"stay" doc:"Of these, how many have another path that is as good or better, so that only some routers change"`
	Move     uint64   `ch:"move" json:"move" doc:"Of these, how many continue on another path"`
	Lost     uint64   `ch:"lost" json:"lost" doc:"Of these, how many have no other path that is known"`
	Examples []string `ch:"examples" json:"examples" doc:"Some without another path"`
}

// Alternative is where traffic would go instead.
type Alternative struct {
	Family       string `ch:"family" json:"family"`
	To           string `ch:"to" json:"to" doc:"A next hop, or the neighboring AS"`
	Destinations uint64 `ch:"destinations" json:"destinations"`
}

func (l *Loss) table(q *query, families []string) string {
	hit, alt := "has(as_path_asns, "+q.u32(l.ASN)+")", "toString(as_path_asns[1])"
	cond := ""
	if l.Router != "" {
		hit, alt = "next_hop IN ("+q.list(l.Hops)+")", "toString(next_hop)"
		cond = " AND router_name != " + q.str(l.Router) // Nobody asks it any more.
	}
	in := "1"
	if len(families) > 0 {
		in = "family IN (" + q.list(families) + ")"
	}
	// What routers turned down counts too: it is where they would go. The usual
	// first steps of the decision are enough to tell where most goes.
	rank := "(-toInt64(ifNull(local_pref, 100)), toInt64(as_path_length))"
	return fmt.Sprintf(`(SELECT family, rd, nlri, countIf((%[1]s) AND %[4]s) AS gone, countIf(NOT (%[1]s)) AS others,
		  minIf(%[2]s, (%[1]s) AND %[4]s) AS was, minIf(%[2]s, NOT (%[1]s)) AS next, argMinIf(%[3]s, %[2]s, NOT (%[1]s)) AS to
		FROM rib FINAL WHERE rib NOT LIKE 'adj-out%%' AND evpn_type IN (0, 2, 5) AND %[5]s%[6]s GROUP BY family, rd, nlri HAVING gone > 0)`, hit, rank, alt, inUse, in, cond)
}

// WhatIf answers what would happen to the destinations behind something.
func (s *Store) WhatIf(ctx context.Context, l *Loss, families []string) ([]Outcome, []Alternative, error) {
	q := newQuery()
	outcomes, err := fetch[Outcome](ctx, s, `SELECT toString(family) AS family, count() AS affected, countIf(others > 0 AND next <= was) AS stay,
		countIf(others > 0 AND next > was) AS move, countIf(others = 0) AS lost, arraySort(groupArrayIf(50)(if(rd = '', nlri, concat(rd, ' ', nlri)), others = 0)) AS examples
		FROM `+l.table(q, families)+` GROUP BY family ORDER BY affected DESC`, q)
	if err != nil {
		return nil, nil, err
	}
	q = newQuery()
	alternatives, err := fetch[Alternative](ctx, s, `SELECT toString(family) AS family, to, count() AS destinations FROM `+l.table(q, families)+`
		WHERE others > 0 GROUP BY family, to ORDER BY destinations DESC, to LIMIT 200`, q)
	return outcomes, alternatives, err
}

// Reached is a network that others carry the traffic to.
type Reached struct {
	ASN          uint32 `ch:"asn"`
	Destinations uint64 `ch:"destinations"` // On paths through it, its own included.
	Originated   uint64 `ch:"originated"`
}

// Beyond ranks the networks behind the neighbors, without the neighbors.
func (s *Store) Beyond(ctx context.Context, own []ASNs, limit int) ([]Reached, error) {
	q := newQuery()
	cond := "family IN ('ipv4-unicast', 'ipv6-unicast') AND length(way) > 1 AND " + inNet
	way := beyond("as_path_asns", own) + " AS way"
	return fetch[Reached](ctx, s, fmt.Sprintf(`SELECT asn, uniq(nlri) AS destinations, uniqIf(nlri, origin_as = asn) AS originated
		FROM (SELECT nlri, origin_as, %[4]s FROM rib FINAL WHERE %[1]s) ARRAY JOIN arrayDistinct(arraySlice(way, 2)) AS asn
		WHERE NOT %[2]s AND asn NOT IN (SELECT DISTINCT way[1] FROM (SELECT %[4]s FROM rib FINAL WHERE %[1]s))
		GROUP BY asn ORDER BY destinations DESC, asn LIMIT %[3]d`, cond, oneOf("asn", own), limit, way), q)
}

// PathUse is an AS path that appeared, and what uses it.
type PathUse struct {
	ASNs      []uint32 `ch:"asns"`
	Collector string   `ch:"collector"`
	PeerID    string   `ch:"peer_id"`
	Count     uint64   `ch:"c"`
	Examples  []string `ch:"examples"`
}

// NewPaths lists the different AS paths announced in a window. Paths with sets
// cannot be checked and are left out.
func (s *Store) NewPaths(ctx context.Context, from, to time.Time, only *Mine, limit int) ([]PathUse, error) {
	q := newQuery()
	return fetch[PathUse](ctx, s, fmt.Sprintf(`SELECT arrayCompact(as_path_asns) AS asns, any(toString(collector)) AS collector, any(toString(peer_id)) AS peer_id,
		  uniq(nlri) AS c, arraySort(groupUniqArray(10)(nlri)) AS examples
		FROM route_events WHERE %s AND (%s OR %s) AND withdrawn = 0 AND length(as_path_asns) > 2 AND family IN ('ipv4-unicast', 'ipv6-unicast') AND match(as_path, '^[0-9 ]+$')
		GROUP BY asns LIMIT %d`, q.stored(from, to), q.mine(only), only.passed(), limit), q)
}
