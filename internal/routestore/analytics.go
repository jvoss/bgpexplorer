package routestore

import (
	"context"
	"fmt"
	"time"
)

// FamilyCount is the size of one address family.
type FamilyCount struct {
	Family       string `ch:"family" json:"family"`
	Paths        uint64 `ch:"paths" json:"paths"`
	Destinations uint64 `ch:"destinations" json:"destinations"`
	Peers        uint64 `ch:"peers" json:"peers"`
}

// Families returns the size of each family in the live table.
func (s *Store) Families(ctx context.Context) ([]FamilyCount, error) {
	var out []FamilyCount
	err := s.selectInto(ctx, &out, `SELECT family, count() AS paths, uniq(rd, nlri) AS destinations, uniq(collector, peer_id) AS peers
		FROM rib FINAL GROUP BY family ORDER BY paths DESC`, newQuery())
	return nonNil(out), err
}

// PeerCount is the number of routes from one peer in one family.
type PeerCount struct {
	Collector string `ch:"collector" json:"collector"`
	PeerID    string `ch:"peer_id" json:"peer_id"`
	Family    string `ch:"family" json:"family"`
	Routes    uint64 `ch:"routes" json:"routes"`
}

// PeerCounts returns the newest sampled table size of every peer.
func (s *Store) PeerCounts(ctx context.Context) ([]PeerCount, error) {
	var out []PeerCount
	err := s.selectInto(ctx, &out, `SELECT collector, peer_id, family, routes FROM rib_counts
		WHERE ts = (SELECT max(ts) FROM rib_counts) ORDER BY collector, peer_id, family`, newQuery())
	return nonNil(out), err
}

// ChurnPoint is update activity in one interval.
type ChurnPoint struct {
	Time      time.Time `ch:"t" json:"time"`
	Announces uint64    `ch:"a" json:"announces"`
	Withdraws uint64    `ch:"w" json:"withdraws"`
}

// SeriesFilter narrows time series.
type SeriesFilter struct {
	Collector, PeerID, Family string
	From, To                  time.Time
	Step                      time.Duration
}

func (f *SeriesFilter) conditions(q *query, col string) string {
	base := Filter{Collector: f.Collector, PeerID: f.PeerID}
	if f.Family != "" {
		base.Families = []string{f.Family}
	}
	key, _ := base.conditions(q)
	return where(append(key, col+" >= "+q.time(f.From), col+" < "+q.time(f.To)))
}

func (f *SeriesFilter) seconds() int64 { return max(60, int64(f.Step/time.Second)) }

// Churn returns announcements and withdrawals over time, with empty intervals
// filled in.
func (s *Store) Churn(ctx context.Context, f SeriesFilter) ([]ChurnPoint, error) {
	q := newQuery()
	step := f.seconds()
	cond := f.conditions(q, "minute")
	sql := fmt.Sprintf(`SELECT toStartOfInterval(minute, INTERVAL %[1]d SECOND) AS t, sum(announces) AS a, sum(withdraws) AS w
		FROM churn_1m WHERE %[2]s GROUP BY t ORDER BY t
		WITH FILL FROM toStartOfInterval(toDateTime(%[3]s), INTERVAL %[1]d SECOND) TO toDateTime(%[4]s) STEP %[1]d`,
		step, cond, q.time(f.From), q.time(f.To))
	var out []ChurnPoint
	err := s.selectInto(ctx, &out, sql, q)
	return nonNil(out), err
}

// SizePoint is a table size at one time.
type SizePoint struct {
	Time   time.Time `ch:"t" json:"time"`
	Family string    `ch:"family" json:"family"`
	Routes uint64    `ch:"routes" json:"routes"`
}

// Sizes returns table sizes over time, by family.
func (s *Store) Sizes(ctx context.Context, f SeriesFilter) ([]SizePoint, error) {
	q := newQuery()
	sql := fmt.Sprintf(`SELECT t, family, toUInt64(avg(total)) AS routes FROM (
		  SELECT toStartOfInterval(ts, INTERVAL %d SECOND) AS t, ts, family, sum(routes) AS total
		  FROM rib_counts WHERE %s GROUP BY ts, family)
		GROUP BY t, family ORDER BY t, family`, f.seconds(), f.conditions(q, "ts"))
	var out []SizePoint
	err := s.selectInto(ctx, &out, sql, q)
	return nonNil(out), err
}

// Bucket is one bar of a distribution.
type Bucket struct {
	Key   string `ch:"k" json:"key"`
	Count uint64 `ch:"c" json:"count"`
}

// Distribution names a ranking or histogram over the live table.
type Distribution string

// Supported distributions.
const (
	DistOriginAS     Distribution = "origin_as"
	DistTransitAS    Distribution = "transit_as"
	DistNextHop      Distribution = "next_hop"
	DistCommunity    Distribution = "community"
	DistRouteTarget  Distribution = "route_target"
	DistPrefixLength Distribution = "prefix_length"
	DistPathLength   Distribution = "as_path_length"
	DistEVPNType     Distribution = "evpn_type"
	DistVNI          Distribution = "vni"
)

// Counting destinations, not paths, keeps a prefix seen by ten peers from
// counting ten times.
var distributions = map[Distribution]struct{ expr, from, where, order string }{
	DistOriginAS:     {"toString(origin_as)", "rib FINAL", "origin_as != 0", "c DESC, k"},
	DistTransitAS:    {"toString(asn)", "rib FINAL ARRAY JOIN arrayDistinct(as_path_asns) AS asn", "asn != origin_as", "c DESC, k"},
	DistNextHop:      {"toString(next_hop)", "rib FINAL", "next_hop != ''", "c DESC, k"},
	DistCommunity:    {"toString(x)", "rib FINAL ARRAY JOIN arrayConcat(communities, large_communities) AS x", "1", "c DESC, k"},
	DistRouteTarget:  {"toString(rt)", "rib FINAL ARRAY JOIN route_targets AS rt", "1", "c DESC, k"},
	DistPrefixLength: {"toString(prefix_len)", "rib FINAL", "evpn_type IN (0, 5) AND family != 'l2vpn-vpls'", "toUInt8(k)"},
	DistPathLength:   {"toString(as_path_length)", "rib FINAL", "1", "toUInt16(k)"},
	DistEVPNType:     {"toString(evpn_type)", "rib FINAL", "evpn_type != 0", "toUInt8(k)"},
	DistVNI:          {"toString(l)", "rib FINAL ARRAY JOIN labels AS l", "family = 'l2vpn-evpn' AND encapsulation = 'vxlan' AND l != 0", "c DESC, k"},
}

// Distribution counts destinations by an attribute.
func (s *Store) Distribution(ctx context.Context, d Distribution, family string, limit int) ([]Bucket, error) {
	spec, ok := distributions[d]
	if !ok {
		return nil, fmt.Errorf("unknown distribution %q", d)
	}
	q := newQuery()
	cond := spec.where
	if family != "" {
		cond += " AND family = " + q.str(family)
	}
	sql := fmt.Sprintf("SELECT %s AS k, uniq(family, rd, nlri) AS c FROM %s WHERE %s GROUP BY k ORDER BY %s LIMIT %d",
		spec.expr, spec.from, cond, spec.order, limit)
	var out []Bucket
	err := s.selectInto(ctx, &out, sql, q)
	return nonNil(out), err
}

// Flapper is a destination that changes often.
type Flapper struct {
	Family    string    `ch:"family" json:"family"`
	NLRI      string    `ch:"nlri" json:"nlri"`
	RD        string    `ch:"rd" json:"rd,omitempty"`
	Changes   uint64    `ch:"changes" json:"changes"`
	Withdraws uint64    `ch:"withdraws" json:"withdraws"`
	Peers     uint64    `ch:"peers" json:"peers"`
	Last      time.Time `ch:"last" json:"last"`
}

// Flappers ranks destinations by number of changes since a time.
func (s *Store) Flappers(ctx context.Context, since time.Time, minChanges uint64, limit int) ([]Flapper, error) {
	q := newQuery()
	t := q.time(since)
	sql := fmt.Sprintf(`SELECT family, nlri, rd, max(n) AS changes, sum(w) AS withdraws,
		  count() AS peers, max(m) AS last
		FROM (SELECT family, nlri, rd, count() AS n, countIf(kind = 'withdraw') AS w, max(ts) AS m
		      FROM route_events WHERE ts >= %s AND kind != 'keyframe'
		      GROUP BY family, nlri, rd, collector, peer_id, path_id HAVING n >= %s)
		GROUP BY family, nlri, rd ORDER BY changes DESC, nlri LIMIT %d`, t, q.u64(minChanges), limit)
	var out []Flapper
	err := s.selectInto(ctx, &out, sql, q)
	return nonNil(out), err
}

// TargetUse describes where a route target appears.
type TargetUse struct {
	RouteTarget string   `ch:"rt" json:"route_target"`
	Routes      uint64   `ch:"routes" json:"routes"`
	Families    []string `ch:"families" json:"families"`
	RDs         []string `ch:"rds" json:"rds" doc:"Up to 20 route distinguishers"`
	NextHops    []string `ch:"next_hops" json:"next_hops" doc:"Up to 20 next hops"`
}

// RouteTargets lists every route target in the live table.
func (s *Store) RouteTargets(ctx context.Context, limit int) ([]TargetUse, error) {
	var out []TargetUse
	err := s.selectInto(ctx, &out, fmt.Sprintf(`SELECT toString(rt) AS rt, uniq(family, rd, nlri) AS routes,
		arraySort(groupUniqArray(toString(family))) AS families, arraySort(groupUniqArray(20)(toString(rd))) AS rds,
		arraySort(groupUniqArray(20)(toString(next_hop))) AS next_hops
		FROM rib FINAL ARRAY JOIN route_targets AS rt GROUP BY rt ORDER BY routes DESC, rt LIMIT %d`, limit), newQuery())
	return nonNil(out), err
}

// Member is a PE that exports into a set of route targets.
type Member struct {
	NextHop      string    `ch:"next_hop" json:"next_hop"`
	RD           string    `ch:"rd" json:"rd"`
	Family       string    `ch:"family" json:"family"`
	Routes       uint64    `ch:"routes" json:"routes"`
	RouteTargets []string  `ch:"rts" json:"route_targets"`
	Labels       []uint32  `ch:"labels" json:"labels" doc:"Up to 10 labels or VNIs"`
	LastChange   time.Time `ch:"last_change" json:"last_change"`
}

// Members lists the PEs and distinguishers that export any of the targets.
func (s *Store) Members(ctx context.Context, rts []string) ([]Member, error) {
	if len(rts) == 0 {
		return []Member{}, nil
	}
	q := newQuery()
	sql := `SELECT toString(next_hop) AS next_hop, toString(rd) AS rd, toString(family) AS family, uniq(nlri) AS routes,
		arraySort(arrayDistinct(flatten(groupUniqArray(20)(arrayMap(x -> toString(x), route_targets))))) AS rts,
		arraySort(groupUniqArrayArray(10)(labels)) AS labels, max(changed_at) AS last_change
		FROM rib FINAL WHERE hasAny(route_targets, [` + q.list(rts) + `])
		GROUP BY next_hop, rd, family ORDER BY next_hop, rd, family LIMIT 5000`
	var out []Member
	err := s.selectInto(ctx, &out, sql, q)
	return nonNil(out), err
}

// Coverage says how far history reaches.
type Coverage struct {
	Oldest time.Time `ch:"oldest" json:"oldest"`
	Events uint64    `ch:"events" json:"events"`
	Bytes  uint64    `ch:"bytes" json:"bytes"`
}

// Coverage reads table metadata only, so it is cheap at any size.
func (s *Store) Coverage(ctx context.Context) (Coverage, error) {
	var out []Coverage
	err := s.selectInto(ctx, &out, `SELECT toDateTime(min(min_time), 'UTC') AS oldest, sum(rows) AS events, sum(bytes_on_disk) AS bytes
		FROM system.parts WHERE active AND database = currentDatabase() AND table = 'route_events'`, newQuery())
	if err != nil || len(out) == 0 {
		return Coverage{}, err
	}
	return out[0], nil
}
