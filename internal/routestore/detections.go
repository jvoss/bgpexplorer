package routestore

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// Queries behind the anomaly detectors. Each covers a time window in one
// set-based statement and caps its output, so a storm costs no more to
// examine than a quiet minute.

const detectionLimit = 500

// settled is how long an origin must have been known before a different one
// counts as a change. It keeps an initial table load from alarming.
const settled = 10 * time.Minute

// OriginChange is a known prefix with a new origin AS, or a new prefix inside
// a known one with an unrelated origin.
type OriginChange struct {
	Family     string     `ch:"family"`
	Addr       netip.Addr `ch:"prefix_addr"`
	Len        uint8      `ch:"prefix_len"`
	Origin     uint32     `ch:"origin"`
	Path       string     `ch:"path"`
	Collector  string     `ch:"collector"`
	PeerID     string     `ch:"peer_id"`
	ParentAddr netip.Addr `ch:"parent_addr"`
	ParentLen  uint8      `ch:"parent_len"`
	Known      []uint32   `ch:"known"`
}

// Prefix returns the affected prefix.
func (o *OriginChange) Prefix() netip.Prefix {
	return netip.PrefixFrom(o.Addr.Unmap(), int(o.Len))
}

// Parent returns the known prefix that covers the affected one.
func (o *OriginChange) Parent() netip.Prefix {
	return netip.PrefixFrom(o.ParentAddr.Unmap(), int(o.ParentLen))
}

// announced yields each prefix and origin first announced in the window.
func announced(q *query, from, to time.Time) string {
	f, t := q.time(from), q.time(to)
	return fmt.Sprintf(`SELECT family, prefix_addr, prefix_len, origin_as AS origin, argMax(as_path, seq) AS path, argMax(as_path_asns, seq) AS asns,
		  argMax(toString(collector), seq) AS collector, argMax(toString(peer_id), seq) AS peer_id
		FROM route_events WHERE ts >= %s AND ts < %s AND kind = 'announce' AND origin_as != 0 AND family IN ('ipv4-unicast', 'ipv6-unicast')
		GROUP BY family, prefix_addr, prefix_len, origin_as`, f, t)
}

// NewOrigins finds known prefixes announced by an AS that never announced them
// before.
func (s *Store) NewOrigins(ctx context.Context, from, to time.Time) ([]OriginChange, error) {
	q := newQuery()
	a := announced(q, from, to)
	sql := fmt.Sprintf(`WITH a AS (%s),
		h AS (SELECT family, prefix_addr, prefix_len, groupArrayIf(origin_as, first < %s) AS known, groupArray(origin_as) AS o, groupArray(first) AS f
		      FROM (SELECT family, prefix_addr, prefix_len, origin_as, min(first_seen) AS first FROM prefix_origins
		            WHERE (family, prefix_addr, prefix_len) IN (SELECT family, prefix_addr, prefix_len FROM a)
		            GROUP BY family, prefix_addr, prefix_len, origin_as)
		      GROUP BY family, prefix_addr, prefix_len)
		SELECT toString(a.family) AS family, a.prefix_addr AS prefix_addr, a.prefix_len AS prefix_len, a.origin AS origin, a.path AS path,
		       a.collector AS collector, a.peer_id AS peer_id, a.prefix_addr AS parent_addr, a.prefix_len AS parent_len, arraySort(h.known) AS known
		FROM a INNER JOIN h ON a.family = h.family AND a.prefix_addr = h.prefix_addr AND a.prefix_len = h.prefix_len
		WHERE notEmpty(h.known) AND NOT has(h.known, a.origin) AND h.f[indexOf(h.o, a.origin)] >= %s
		ORDER BY prefix_addr LIMIT %d`, a, q.time(from.Add(-settled)), q.time(from), detectionLimit)
	return fetch[OriginChange](ctx, s, sql, q)
}

// NewSpecifics finds new prefixes inside a known prefix whose origin is not in
// the new path. A customer announcing part of its provider's block through
// that provider has the provider in the path and is not reported.
func (s *Store) NewSpecifics(ctx context.Context, from, to time.Time) ([]OriginChange, error) {
	q := newQuery()
	a := announced(q, from, to)
	f := q.time(from)
	sql := fmt.Sprintf(`WITH a AS (%s),
		fresh AS (SELECT * FROM a WHERE (family, prefix_addr, prefix_len) NOT IN (
		    SELECT family, prefix_addr, prefix_len FROM prefix_origins WHERE first_seen < %s) LIMIT 20000),
		c AS (SELECT *, if(family = 'ipv4-unicast', 96, 0) AS off, arrayJoin(range(if(family = 'ipv4-unicast', 8, 16), prefix_len)) AS n,
		      tupleElement(IPv6CIDRToRange(prefix_addr, toUInt8(off + n)), 1) AS net FROM fresh)
		SELECT toString(c.family) AS family, c.prefix_addr AS prefix_addr, c.prefix_len AS prefix_len, c.origin AS origin, any(c.path) AS path,
		       any(c.collector) AS collector, any(c.peer_id) AS peer_id, argMax(c.net, c.n) AS parent_addr, toUInt8(max(c.n)) AS parent_len,
		       argMax(h.known, c.n) AS known
		FROM c INNER JOIN (
		  SELECT family, prefix_addr, prefix_len, arraySort(groupUniqArray(origin_as)) AS known FROM prefix_origins WHERE first_seen < %s
		  AND (family, prefix_addr, prefix_len) IN (SELECT family, net, toUInt8(n) FROM c) GROUP BY family, prefix_addr, prefix_len
		) AS h ON h.family = c.family AND h.prefix_addr = c.net AND h.prefix_len = toUInt8(c.n)
		GROUP BY c.family, c.prefix_addr, c.prefix_len, c.origin
		HAVING NOT hasAny(argMax(c.asns, c.n), argMax(h.known, c.n))
		ORDER BY prefix_addr LIMIT %d`, a, f, q.time(from.Add(-settled)), detectionLimit)
	return fetch[OriginChange](ctx, s, sql, q)
}

// OriginPair is an announced prefix and origin at one peer.
type OriginPair struct {
	Collector string     `ch:"collector"`
	PeerID    string     `ch:"peer_id"`
	Family    string     `ch:"family"`
	Addr      netip.Addr `ch:"prefix_addr"`
	Len       uint8      `ch:"prefix_len"`
	Origin    uint32     `ch:"origin_as"`
}

// OriginPairs lists announcements for origin validation.
func (s *Store) OriginPairs(ctx context.Context, from, to time.Time, limit int) ([]OriginPair, error) {
	q := newQuery()
	return fetch[OriginPair](ctx, s, fmt.Sprintf(`SELECT DISTINCT collector, peer_id, family, prefix_addr, prefix_len, origin_as FROM route_events
		WHERE ts >= %s AND ts < %s AND kind = 'announce' AND length(as_path_asns) > 0 AND family IN ('ipv4-unicast', 'ipv6-unicast') LIMIT %d`,
		q.time(from), q.time(to), limit), q)
}

// Hygiene counts routes of one peer that break a common filtering rule.
type Hygiene struct {
	Rule      string   `ch:"rule"`
	Collector string   `ch:"collector"`
	PeerID    string   `ch:"peer_id"`
	Family    string   `ch:"family"`
	Count     uint64   `ch:"c"`
	Examples  []string `ch:"examples"`
}

var bogons = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/3"), netip.MustParsePrefix("100::/64"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("ff00::/8"),
}

// HygieneIssues finds externally learned routes (those with an AS path) that a
// border filter should have stopped.
func (s *Store) HygieneIssues(ctx context.Context, from, to time.Time) ([]Hygiene, error) {
	q := newQuery()
	ranges := make([]string, len(bogons))
	for i, b := range bogons {
		ranges[i] = fmt.Sprintf("(prefix_addr BETWEEN toIPv6('%s') AND toIPv6('%s') AND prefix_len >= %d)", mapped(b.Addr()), mapped(lastAddr(b)), b.Bits())
	}
	sql := fmt.Sprintf(`SELECT rule, toString(collector) AS collector, toString(peer_id) AS peer_id, toString(family) AS family,
		  uniq(nlri) AS c, arraySort(groupUniqArray(10)(nlri)) AS examples
		FROM (SELECT collector, peer_id, family, nlri, arrayJoin(arrayFilter(x -> x != '', [
		    if(%s, 'bogon-prefix', ''),
		    if(arrayExists(a -> a IN (0, 23456) OR a BETWEEN 64496 AND 65551 OR a >= 4200000000, as_path_asns), 'bogon-asn', ''),
		    if((family = 'ipv4-unicast' AND prefix_len > 24) OR (family = 'ipv6-unicast' AND prefix_len > 48), 'too-specific', ''),
		    if(as_path_length >= 50, 'long-path', '')])) AS rule
		  FROM route_events WHERE ts >= %s AND ts < %s AND kind = 'announce' AND notEmpty(as_path_asns) AND family IN ('ipv4-unicast', 'ipv6-unicast'))
		GROUP BY rule, collector, peer_id, family ORDER BY c DESC LIMIT %d`, strings.Join(ranges, " OR "), q.time(from), q.time(to), detectionLimit)
	return fetch[Hygiene](ctx, s, sql, q)
}

// Leak is an AS seen between two transit-free networks, which no valid
// customer, peer or provider chain allows.
type Leak struct {
	Leaker    uint32   `ch:"leaker"`
	Count     uint64   `ch:"c"`
	Examples  []string `ch:"examples"`
	Path      string   `ch:"path"`
	Collector string   `ch:"collector"`
	PeerID    string   `ch:"peer_id"`
}

// Leaks finds valley paths given a list of transit-free ASNs.
func (s *Store) Leaks(ctx context.Context, from, to time.Time, transitFree []uint32) ([]Leak, error) {
	if len(transitFree) == 0 {
		return nil, nil
	}
	q := newQuery()
	top := strings.Trim(strings.ReplaceAll(fmt.Sprint(transitFree), " ", ","), "[]")
	sql := fmt.Sprintf(`WITH [%s]::Array(UInt32) AS top
		SELECT leaker, uniq(nlri) AS c, arraySort(groupUniqArray(10)(nlri)) AS examples, any(as_path) AS path,
		       any(toString(collector)) AS collector, any(toString(peer_id)) AS peer_id
		FROM (SELECT nlri, as_path, collector, peer_id, arrayCompact(as_path_asns) AS p, arrayFilter(i -> has(top, p[i]), arrayEnumerate(p)) AS idx,
		        p[arrayFirst(i -> i > idx[1] AND NOT has(top, p[i]), arrayEnumerate(p))] AS leaker
		      FROM route_events WHERE ts >= %s AND ts < %s AND kind = 'announce' AND family IN ('ipv4-unicast', 'ipv6-unicast')
		        AND length(idx) >= 2 AND idx[-1] - idx[1] + 1 > length(idx))
		GROUP BY leaker ORDER BY c DESC LIMIT %d`, top, q.time(from), q.time(to), detectionLimit)
	return fetch[Leak](ctx, s, sql, q)
}

// SizeChange is a large jump in what a peer announces.
type SizeChange struct {
	Collector string `ch:"collector"`
	PeerID    string `ch:"peer_id"`
	Family    string `ch:"family"`
	Before    uint64 `ch:"before"`
	After     uint64 `ch:"after"`
}

// SizeChanges compares the newest table sizes with those from a while ago.
func (s *Store) SizeChanges(ctx context.Context, now time.Time, window time.Duration, minRoutes uint64) ([]SizeChange, error) {
	q := newQuery()
	sql := fmt.Sprintf(`SELECT toString(collector) AS collector, toString(peer_id) AS peer_id, toString(family) AS family, argMin(routes, ts) AS before,
		  if(max(ts) = (SELECT max(ts) FROM rib_counts), argMax(routes, ts), 0) AS after
		FROM rib_counts WHERE ts >= %s AND ts <= %s GROUP BY collector, peer_id, family
		HAVING (before >= %[3]s AND after < before * 0.7) OR (after >= %[3]s AND before > 0 AND after > before * 1.5 AND after - before >= %[3]s)
		LIMIT %[4]d`, q.time(now.Add(-window)), q.time(now), q.u64(minRoutes), detectionLimit)
	return fetch[SizeChange](ctx, s, sql, q)
}

// Storm is update activity far above a peer's own normal.
type Storm struct {
	Collector string  `ch:"collector"`
	PeerID    string  `ch:"peer_id"`
	Current   float64 `ch:"current"`
	Mean      float64 `ch:"mean"`
	Deviation float64 `ch:"deviation"`
}

// Storms compares the last five minutes with the previous day. Peers with less
// than an hour of history are skipped.
func (s *Store) Storms(ctx context.Context, now time.Time, minPerMinute float64) ([]Storm, error) {
	q := newQuery()
	now = now.Truncate(time.Minute)
	recent := q.time(now.Add(-5 * time.Minute))
	sql := fmt.Sprintf(`SELECT toString(collector) AS collector, toString(peer_id) AS peer_id,
		  sumIf(n, minute >= %[1]s) / 5 AS current, sumIf(n, minute < %[1]s) / span AS mean,
		  sqrt(greatest(0, sumIf(n * n, minute < %[1]s) / span - mean * mean)) AS deviation, dateDiff('minute', min(minute), toDateTime(%[1]s)) AS span
		FROM (SELECT minute, collector, peer_id, toFloat64(sum(announces + withdraws)) AS n FROM churn_1m
		      WHERE minute >= %[2]s AND minute < %[3]s GROUP BY minute, collector, peer_id)
		GROUP BY collector, peer_id HAVING span >= 60 AND current >= %[4]f AND current > mean + 6 * deviation LIMIT %[5]d`,
		recent, q.time(now.Add(-24*time.Hour)), q.time(now), minPerMinute, detectionLimit)
	var rows []struct {
		Storm
		Span int64 `ch:"span"`
	}
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return nil, err
	}
	out := make([]Storm, len(rows))
	for i := range rows {
		out[i] = rows[i].Storm
	}
	return out, nil
}

// MACMove is a MAC address moving between VTEPs too often.
type MACMove struct {
	MAC      string   `ch:"mac"`
	RT       string   `ch:"rt"`
	Moves    uint64   `ch:"moves"`
	NextHops []string `ch:"next_hops"`
}

// MACMoves applies the duplicate MAC rule of RFC 7432 section 15.1. Moves
// inside one Ethernet segment are multihoming, not mobility.
func (s *Store) MACMoves(ctx context.Context, now time.Time, window time.Duration, moves int) ([]MACMove, error) {
	q := newQuery()
	sql := fmt.Sprintf(`SELECT mac, rt, toUInt64(uniqExact(mac_mobility) - 1) AS moves, arraySort(groupUniqArray(10)(toString(next_hop))) AS next_hops
		FROM (SELECT mac, toString(route_targets[1]) AS rt, ifNull(mac_mobility, 0) AS mac_mobility, next_hop FROM route_events
		      WHERE ts >= %s AND ts < %s AND family = 'l2vpn-evpn' AND evpn_type = 2 AND kind = 'announce' AND esi = '')
		GROUP BY mac, rt HAVING moves >= %d AND length(next_hops) > 1 ORDER BY moves DESC LIMIT %d`,
		q.time(now.Add(-window)), q.time(now), moves, detectionLimit)
	return fetch[MACMove](ctx, s, sql, q)
}

// DuplicateIP is one address claimed by several MACs in one segment.
type DuplicateIP struct {
	Addr     netip.Addr `ch:"prefix_addr"`
	RT       string     `ch:"rt"`
	MACs     []string   `ch:"macs"`
	NextHops []string   `ch:"next_hops"`
}

// DuplicateIPs scans live EVPN host routes.
func (s *Store) DuplicateIPs(ctx context.Context) ([]DuplicateIP, error) {
	return fetch[DuplicateIP](ctx, s, fmt.Sprintf(`SELECT prefix_addr, toString(route_targets[1]) AS rt, arraySort(groupUniqArray(10)(mac)) AS macs,
		  arraySort(groupUniqArray(10)(toString(next_hop))) AS next_hops
		FROM rib FINAL WHERE family = 'l2vpn-evpn' AND evpn_type = 2 AND prefix_len > 0 AND NOT isIPAddressInRange(toString(prefix_addr), 'fe80::/10')
		GROUP BY prefix_addr, rt HAVING length(macs) > 1 LIMIT %d`, detectionLimit), newQuery())
}

// RDTargets is the set of route targets one distinguisher exports.
type RDTargets struct {
	RD       string   `ch:"rd"`
	Targets  []string `ch:"rts"`
	NextHops []string `ch:"next_hops"`
}

// RDTargets groups live VPN routes by distinguisher.
func (s *Store) RDTargets(ctx context.Context) ([]RDTargets, error) {
	return fetch[RDTargets](ctx, s, `SELECT toString(rd) AS rd, arraySort(groupUniqArray(toString(rt))) AS rts,
		arraySort(groupUniqArray(10)(toString(next_hop))) AS next_hops
		FROM rib FINAL ARRAY JOIN route_targets AS rt WHERE rd != '' GROUP BY rd HAVING length(rts) > 1 LIMIT 50000`, newQuery())
}

// LostDefault is a peer that withdrew its default route.
type LostDefault struct {
	Collector string `ch:"collector"`
	PeerID    string `ch:"peer_id"`
	Family    string `ch:"family"`
	NLRI      string `ch:"nlri"`
	RD        string `ch:"rd"`
}

// LostDefaults finds default routes whose last change in the window was a
// withdrawal.
func (s *Store) LostDefaults(ctx context.Context, from, to time.Time) ([]LostDefault, error) {
	q := newQuery()
	return fetch[LostDefault](ctx, s, fmt.Sprintf(`SELECT toString(collector) AS collector, toString(peer_id) AS peer_id, toString(family) AS family, nlri, toString(rd) AS rd
		FROM route_events WHERE ts >= %s AND ts < %s AND kind != 'keyframe' AND prefix_len = 0
		  AND nlri IN ('0.0.0.0/0', '::/0', '[5]:[0]:[0]:[0.0.0.0]', '[5]:[0]:[0]:[::]')
		GROUP BY collector, peer_id, family, nlri, rd HAVING argMax(withdrawn, seq) = 1 LIMIT %d`, q.time(from), q.time(to), detectionLimit), q)
}
