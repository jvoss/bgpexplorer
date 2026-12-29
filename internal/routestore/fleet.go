package routestore

import (
	"context"
	"fmt"
	"net/netip"
	"time"
)

// DestinationSummary is one destination, however many routers carry it.
type DestinationSummary struct {
	Family     string     `ch:"family" json:"family"`
	PrefixAddr netip.Addr `ch:"prefix_addr" json:"-"`
	PrefixLen  uint8      `ch:"prefix_len" json:"-"`
	NLRI       string     `ch:"nlri" json:"nlri"`
	RD         string     `ch:"rd" json:"rd,omitempty"`
	Routers    uint64     `ch:"routers" json:"routers" doc:"Routers with a matching path"`
	Paths      uint64     `ch:"paths" json:"paths" doc:"Matching paths in all views"`
	ASPaths    []string   `ch:"as_paths" json:"as_paths" doc:"Most common AS paths"`
	ASPathN    uint64     `ch:"as_path_n" json:"as_path_count" doc:"Distinct AS paths"`
	NextHops   uint64     `ch:"next_hops" json:"next_hop_count" doc:"Distinct next hops"`
	UsedPaths  uint64     `ch:"used" json:"used_paths" doc:"Distinct paths that routers say they use, whatever their next hop. 0 when they only report what they received, or offer with ADD-PATH"`
	OriginASNs []uint32   `ch:"origins" json:"origin_asns"`
	RTs        []string   `ch:"rts" json:"route_targets"`
	// Targets are those that can put it into a VRF, not only the first ones.
	Targets  []string `ch:"vpn_rts" json:"-"`
	Global   bool     `ch:"in_global" json:"global" doc:"Whether some router has it in the global table"`
	PeerRDs  []string `ch:"peer_rds" json:"peer_rds" doc:"Distinguishers of VRFs that routers report over BMP and that have it, at most three"`
	Reported []string `ch:"reported" json:"-"` // Router and distinguisher of some of these VRFs.
	// Away has collector and peer of some of the views, if none but those of the
	// filter has the destination.
	Away           []string   `ch:"away" json:"-"`
	LastKnownSince *time.Time `ch:"-" json:"last_known_since,omitempty" doc:"The sessions with all routers that have it are down, the last one since then. This is what was last known"`
	NextHopList    []string   `ch:"hops" json:"next_hops" doc:"The first next hops, at most three"`
	ChangedAt      time.Time  `ch:"last_change" json:"changed_at"`
}

// ownTable tells the VRFs that routers report from each other and from the
// global table. A distinguisher can be a number that only its router knows.
const ownTable = "if(peer_rd = '', '', concat(toString(router_name), ' ', toString(peer_rd)))"

const groupKey = "family, prefix_addr, prefix_len, nlri, rd"

// pathColumns make a path what it is. The next hop is left out: one path can
// leave through several routers. perspective tells paths apart in the same way.
const pathColumns = "origin, as_path_text, as_path_asns, med, local_pref, communities, large_communities, ext_communities, labels"

const pathHash = `cityHash64(origin, as_path_text, as_path_asns, ifNull(toString(med), ''), ifNull(toString(local_pref), ''),
	communities, large_communities, ext_communities, labels)`

// Destinations is like Routes, with one row for each destination.
func (s *Store) Destinations(ctx context.Context, f *Filter, after string, limit int) ([]DestinationSummary, string, error) {
	q := newQuery()
	page := ""
	if after != "" {
		c, err := decodeCursor(after)
		if err != nil {
			return nil, "", err
		}
		page = fmt.Sprintf(" AND (%s) > (%s, toIPv6(%s), %s, %s, %s)", groupKey, q.str(c.Family), q.str(c.Addr), q.arg("UInt8", c.Len), q.str(c.NLRI), q.str(c.RD))
	}
	columns := groupKey
	if f.Match == MatchLongest {
		columns += ", router_name, peer_rd"
	}
	keys, err := s.state(ctx, q, f, columns)
	if err != nil {
		return nil, "", err
	}
	own, away := "", "emptyArrayString()"
	if len(f.Away) > 0 {
		own = ", collector, peer_id"
		away = "if(countIf(" + among(q, f.Away) + ") = count(), groupUniqArray(1000)(concat(toString(collector), '\n', toString(peer_id))), emptyArrayString())"
	}
	wide, err := s.state(ctx, q, f, groupKey+", router_name, next_hop, as_path, origin_as, route_targets, changed_at, peer_rd, rib, source, "+pathColumns+own)
	if err != nil {
		return nil, "", err
	}
	// In the order of the key, ClickHouse stops reading when the page is full.
	pick := fmt.Sprintf("SELECT DISTINCT %[1]s FROM (%[2]s) WHERE 1%[3]s ORDER BY %[1]s LIMIT %[4]d", groupKey, keys, page, limit+1)
	if f.Match == MatchLongest {
		pick = fmt.Sprintf("SELECT * FROM (SELECT DISTINCT %[1]s FROM (SELECT *, max(prefix_len) OVER (PARTITION BY family, rd, %[5]s) AS best FROM (%[2]s)) WHERE prefix_len = best%[3]s) ORDER BY %[1]s LIMIT %[4]d", groupKey, keys, page, limit+1, ownTable)
	}
	sql := fmt.Sprintf(`SELECT %[1]s, uniqExact(router_name) AS routers, count() AS paths, topK(3)(as_path) AS as_paths, uniqExact(as_path) AS as_path_n,
		uniqExact(next_hop) AS next_hops, arraySort(groupUniqArrayIf(5)(origin_as, origin_as != 0)) AS origins,
		arraySort(groupUniqArrayArray(10)(route_targets)) AS rts, max(changed_at) AS last_change,
		arraySort(groupUniqArrayArrayIf(10000)(route_targets, rd != '' OR peer_rd != '')) AS vpn_rts,
		countIf(rd = '' AND peer_rd = '') > 0 AS in_global,
		arraySort(groupUniqArrayIf(3)(peer_rd, peer_rd != '')) AS peer_rds,
		groupUniqArrayIf(1000)(concat(toString(router_name), '\n', toString(peer_rd)), peer_rd != '') AS reported, arraySort(groupUniqArrayIf(3)(next_hop, next_hop != '')) AS hops,
		uniqExactIf(%[4]s, rib = 'loc-rib' OR (source = 'bgp' AND NOT decides AND offers = 1)) AS used, %[5]s AS away
		FROM (SELECT *, max(rib = 'loc-rib') OVER (PARTITION BY %[1]s, router_name) AS decides,
			uniqExactIf((%[4]s, next_hop), source = 'bgp') OVER (PARTITION BY %[1]s, router_name) AS offers FROM (%[2]s) WHERE (%[1]s) IN (%[3]s))
		GROUP BY %[1]s ORDER BY %[1]s`, groupKey, wide, pick, pathHash, away)
	rows, err := fetch[DestinationSummary](ctx, s, sql, q)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		l := &rows[limit-1]
		next = encodeCursor(&Route{Family: l.Family, PrefixAddr: l.PrefixAddr, PrefixLen: l.PrefixLen, NLRI: l.NLRI, RD: l.RD})
	}
	return rows, next, nil
}

// Moment is one thing that happened to a destination. Routers that made the
// same change within seconds of each other share a moment.
type Moment struct {
	Time     time.Time `ch:"t" json:"time" doc:"When the last router had changed"`
	Began    time.Time `ch:"began" json:"began"`
	Kind     string    `ch:"what" json:"kind" enum:"announce,withdraw"`
	Family   string    `ch:"family" json:"family"`
	NLRI     string    `ch:"nlri" json:"nlri"`
	RD       string    `ch:"rd" json:"rd,omitempty"`
	ASPath   string    `ch:"path" json:"as_path"`
	NextHops []string  `ch:"hops" json:"next_hops" doc:"At most five"`
	Routers  uint64    `ch:"routers" json:"routers"`
	Names    []string  `ch:"names" json:"router_names" doc:"At most five"`
	Changes  uint64    `ch:"changes" json:"changes" doc:"Changes in all views"`
}

const momentSeconds = 10

// Moments returns grouped changes, newest first.
func (s *Store) Moments(ctx context.Context, f *Filter, from, to time.Time, limit int) ([]Moment, error) {
	q := newQuery()
	key, content := f.conditions(q)
	conds := append(append(key, content...), q.during(from, to))
	return fetch[Moment](ctx, s, fmt.Sprintf(`SELECT max(ts) AS t, min(ts) AS began, if(any(withdrawn) = 1, 'withdraw', 'announce') AS what, family, nlri, rd,
		if(any(withdrawn) = 1, '', as_path) AS path, arraySort(groupUniqArrayIf(5)(next_hop, withdrawn = 0)) AS hops, uniqExact(router_name) AS routers,
		arraySort(groupUniqArray(5)(router_name)) AS names, count() AS changes
		FROM route_events WHERE %s
		GROUP BY toStartOfInterval(toDateTime(ts), INTERVAL %d SECOND), family, nlri, rd, withdrawn, if(withdrawn = 1, '', as_path) AS as_path
		ORDER BY t DESC, nlri, path LIMIT %d`, where(conds), momentSeconds, limit), q)
}

// Mark counts the changes in one interval.
type Mark struct {
	Time    time.Time `ch:"t" json:"time" doc:"Start of the interval"`
	Changes uint64    `ch:"changes" json:"changes"`
	Routers uint64    `ch:"routers" json:"routers"`
}

// Marks divides a time range into equal intervals and counts their changes.
func (s *Store) Marks(ctx context.Context, f *Filter, from, to time.Time, n int) ([]Mark, error) {
	q := newQuery()
	key, content := f.conditions(q)
	conds := append(append(key, content...), q.during(from, to))
	step := max(1, int64(to.Sub(from).Seconds())/int64(n))
	return fetch[Mark](ctx, s, fmt.Sprintf(`SELECT toStartOfInterval(toDateTime(ts), INTERVAL %d SECOND) AS t, count() AS changes, uniqExact(router_name) AS routers
		FROM route_events WHERE %s GROUP BY t ORDER BY t`, step, where(conds)), q)
}
