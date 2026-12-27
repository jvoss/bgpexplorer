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
func (s *Store) Families(ctx context.Context, without []View) ([]FamilyCount, error) {
	q, cond := newQuery(), "1"
	if len(without) > 0 {
		cond = skip(q, without)
	}
	return fetch[FamilyCount](ctx, s, `SELECT family, count() AS paths, least(uniq(rd, nlri), paths) AS destinations, uniq(collector, peer_id) AS peers
		FROM rib FINAL WHERE `+cond+` GROUP BY family ORDER BY paths DESC`, q)
}

// PeerCount is the number of routes from one peer in one family.
type PeerCount struct {
	Collector string `ch:"collector" json:"collector"`
	PeerID    string `ch:"peer_id" json:"peer_id"`
	Family    string `ch:"family" json:"family"`
	Routes    uint64 `ch:"routes" json:"routes"`
}

// PeerCounts returns the table size of every peer, as its collector last
// reported it.
func (s *Store) PeerCounts(ctx context.Context) ([]PeerCount, error) {
	return fetch[PeerCount](ctx, s, `SELECT collector, peer_id, family, routes FROM table_sizes FINAL WHERE `+newestSizes+` ORDER BY collector, peer_id, family`, newQuery())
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
	Views                     []View // Only these. Nil means all.
	From, To                  time.Time
	Step                      time.Duration
}

// DropPoint is what routers dropped in one interval, by their own count.
type DropPoint struct {
	Time               time.Time `ch:"t" json:"time"`
	Rejected           uint64    `ch:"rejected" json:"rejected" doc:"Prefixes that a policy rejected"`
	ASLoops            uint64    `ch:"as_loops" json:"as_loops" doc:"Updates with the router's own AS in the path"`
	OriginatorLoops    uint64    `ch:"originator_loops" json:"originator_loops"`
	ClusterLoops       uint64    `ch:"cluster_loops" json:"cluster_loops"`
	ConfederationLoops uint64    `ch:"confederation_loops" json:"confederation_loops"`
}

// Drops returns what routers dropped over time, with empty intervals filled in.
// It returns nothing if none of them counted. Routers report totals, so the
// first report in the range only says where counting starts, and a lower one
// that counting started anew.
func (s *Store) Drops(ctx context.Context, f SeriesFilter) ([]DropPoint, error) {
	q := newQuery()
	step := f.seconds()
	cond := f.conditions(q, "minute")
	sql := fmt.Sprintf(`SELECT toStartOfInterval(minute, INTERVAL %[1]d SECOND) AS t, sumIf(more, kind = 'rejected') AS rejected, sumIf(more, kind = 'as-loop') AS as_loops,
		  sumIf(more, kind = 'originator-loop') AS originator_loops, sumIf(more, kind = 'cluster-loop') AS cluster_loops, sumIf(more, kind = 'confederation-loop') AS confederation_loops
		FROM (SELECT minute, kind, value, lagInFrame(toNullable(value)) OVER (PARTITION BY collector, peer_id, kind ORDER BY minute ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS before,
		        multiIf(isNull(before), 0, value >= before, toUInt64(value - assumeNotNull(before)), value) AS more
		      FROM router_drops_1m FINAL WHERE %[2]s)
		GROUP BY t ORDER BY t
		WITH FILL FROM toStartOfInterval(toDateTime(%[3]s), INTERVAL %[1]d SECOND) TO toDateTime(%[4]s) STEP %[1]d`,
		step, cond, q.time(f.From), q.time(f.To))
	counted, err := fetch[struct {
		N uint64 `ch:"n"`
	}](ctx, s, "SELECT count() AS n FROM router_drops_1m WHERE "+cond, q)
	if err != nil || len(counted) == 0 || counted[0].N == 0 {
		return nil, err
	}
	return fetch[DropPoint](ctx, s, sql, q)
}

func (f *SeriesFilter) conditions(q *query, col string) string {
	base := Filter{Collector: f.Collector, PeerID: f.PeerID}
	if f.Family != "" {
		base.Families = []string{f.Family}
	}
	key, _ := base.conditions(q)
	if f.Views != nil {
		key = append(key, among(q, f.Views))
	}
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
	return fetch[ChurnPoint](ctx, s, sql, q)
}

// SizePoint is a table size at one time.
type SizePoint struct {
	Time   time.Time `ch:"t" json:"time"`
	Family string    `ch:"family" json:"family"`
	Routes uint64    `ch:"routes" json:"routes"`
}

// Sizes returns table sizes over time, by family.
func (s *Store) Sizes(ctx context.Context, f SeriesFilter) ([]SizePoint, error) {
	q, idle := newQuery(), "standby = 0"
	if f.Collector != "" || f.PeerID != "" {
		idle = "1" // Naming a collector asks for its own copy.
	}
	sql := fmt.Sprintf(`SELECT t, family, toUInt64(avg(total)) AS routes FROM (
		  SELECT toStartOfInterval(ts, INTERVAL %d SECOND) AS t, ts, family, sum(routes) AS total
		  FROM rib_counts WHERE %s AND %s GROUP BY ts, family)
		GROUP BY t, family ORDER BY t, family`, f.seconds(), f.conditions(q, "ts"), idle)
	return fetch[SizePoint](ctx, s, sql, q)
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
	DistNeighborAS   Distribution = "neighbor_as"
)

// Counting destinations, not paths, keeps a prefix seen by ten peers from
// counting ten times.
var distributions = map[Distribution]struct{ expr, from, where, order string }{
	DistOriginAS:     {"toString(origin_as)", "rib FINAL", "origin_as != 0", "c DESC, k"},
	DistTransitAS:    {"toString(asn)", "rib FINAL ARRAY JOIN arrayDistinct(as_path_asns) AS asn", "asn != origin_as", "c DESC, k"},
	DistNeighborAS:   {"toString(as_path_asns[1])", "rib FINAL", "notEmpty(as_path_asns)", "c DESC, k"},
	DistNextHop:      {"toString(next_hop)", "rib FINAL", "next_hop != ''", "c DESC, k"},
	DistCommunity:    {"toString(x)", "rib FINAL ARRAY JOIN arrayConcat(communities, large_communities) AS x", "1", "c DESC, k"},
	DistRouteTarget:  {"toString(rt)", "rib FINAL ARRAY JOIN route_targets AS rt", "1", "c DESC, k"},
	DistPrefixLength: {"toString(prefix_len)", "rib FINAL", "evpn_type IN (0, 5) AND family != 'l2vpn-vpls'", "toUInt8(k)"},
	DistPathLength:   {"toString(as_path_length)", "rib FINAL", "1", "toUInt16(k)"},
	DistEVPNType:     {"toString(evpn_type)", "rib FINAL", "evpn_type != 0", "toUInt8(k)"},
	DistVNI:          {"toString(l)", "rib FINAL ARRAY JOIN labels AS l", "family = 'l2vpn-evpn' AND encapsulation = 'vxlan' AND l != 0", "c DESC, k"},
}

// Distribution counts destinations by an attribute.
func (s *Store) Distribution(ctx context.Context, d Distribution, family, router string, limit int) ([]Bucket, error) {
	spec, ok := distributions[d]
	if !ok {
		return nil, fmt.Errorf("unknown distribution %q", d)
	}
	q := newQuery()
	cond := spec.where
	if family != "" {
		cond += " AND family = " + q.str(family)
	}
	if router != "" {
		r := q.str(router)
		cond += " AND (router_name = " + r + " OR router = " + r + ")"
	}
	sql := fmt.Sprintf("SELECT %s AS k, uniq(family, rd, nlri) AS c FROM %s WHERE %s GROUP BY k ORDER BY %s LIMIT %d",
		spec.expr, spec.from, cond, spec.order, limit)
	return fetch[Bucket](ctx, s, sql, q)
}

// Distributions counts destinations by an attribute for every family in one
// read, and under an empty family for all together.
func (s *Store) Distributions(ctx context.Context, d Distribution, limit int) (map[string][]Bucket, error) {
	spec, ok := distributions[d]
	if !ok {
		return nil, fmt.Errorf("unknown distribution %q", d)
	}
	rows, err := fetch[struct {
		Family string `ch:"f"`
		Bucket
	}](ctx, s, fmt.Sprintf(`SELECT f, k, sum(n) AS c FROM (SELECT toString(family) AS family, %s AS k, uniq(rd, nlri) AS n FROM %s WHERE %s GROUP BY family, k)
		ARRAY JOIN ['', family] AS f GROUP BY f, k ORDER BY f, %s LIMIT %d BY f`, spec.expr, spec.from, spec.where, spec.order, limit), newQuery())
	out := map[string][]Bucket{}
	for i := range rows {
		out[rows[i].Family] = append(out[rows[i].Family], rows[i].Bucket)
	}
	return out, err
}

// HopUse is how many destinations one router sends to one next hop.
type HopUse struct {
	Router       string `ch:"router"`
	RouterName   string `ch:"router_name"`
	NextHop      string `ch:"next_hop"`
	Destinations uint64 `ch:"destinations"`
}

// HopUses counts, for every router, the destinations behind each next hop. It
// looks at what routers chose: what they advertise over BGP, or their Loc-RIB.
func (s *Store) HopUses(ctx context.Context, family string) ([]HopUse, error) {
	q := newQuery()
	return fetch[HopUse](ctx, s, `SELECT router, router_name, next_hop, uniq(rd, nlri) AS destinations FROM rib FINAL
		WHERE family = `+q.str(family)+` AND (source = 'bgp' OR rib = 'loc-rib') GROUP BY router, router_name, next_hop`, q)
}

// AllHopUses is HopUses for every family, in one read.
func (s *Store) AllHopUses(ctx context.Context) (map[string][]HopUse, error) {
	rows, err := fetch[struct {
		Family string `ch:"f"`
		HopUse
	}](ctx, s, `SELECT toString(family) AS f, router, router_name, next_hop, uniq(rd, nlri) AS destinations FROM rib FINAL
		WHERE source = 'bgp' OR rib = 'loc-rib' GROUP BY family, router, router_name, next_hop`, newQuery())
	out := map[string][]HopUse{}
	for i := range rows {
		out[rows[i].Family] = append(out[rows[i].Family], rows[i].HopUse)
	}
	return out, err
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
	// Of the view with most changes, like Changes.
	SamePath   uint64   `ch:"same_path" json:"same_path" doc:"Changes that left the AS path and next hop as they were"`
	Attributes []string `ch:"attributes" json:"attributes" doc:"What those changed, for example communities or MED"`
}

// carried is what a route can change without going another way. It has to hold
// every attribute but the AS path and the next hop.
var carried = []struct{ name, columns string }{
	{"communities", "communities"}, {"large communities", "large_communities"}, {"extended communities", "ext_communities"}, {"route targets", "route_targets"},
	{"MED", "ifNull(toString(med), '')"}, {"local preference", "ifNull(toString(local_pref), '')"}, {"origin", "origin"}, {"aggregator", "atomic_aggregate, aggregator"},
	{"originator", "originator_id"}, {"cluster list", "cluster_list"}, {"AIGP", "ifNull(toString(aigp), '')"}, {"labels", "labels"}, {"prefix SID", "prefix_sid"},
	{"EVPN attributes", "pmsi_tunnel, encapsulation, router_mac, ifNull(toString(mac_mobility), ''), mac_sticky, esi, gateway"}, {"other attributes", "other_attributes"},
}

// Flappers ranks destinations by number of changes since a time.
// A session reset withdraws and announces every route once. That says nothing
// about the route, so it does not count. With views it looks only at these.
func (s *Store) Flappers(ctx context.Context, since time.Time, minChanges uint64, only *Mine, of []View, limit int) ([]Flapper, error) {
	q := newQuery()
	t := q.u64(nanos(since))
	in := "1"
	if of != nil {
		in = among(q, of)
	}
	const view = "family, nlri, rd, collector, peer_id, path_id"
	ranked := fmt.Sprintf(`SELECT family, nlri, rd, toUInt64(max(n)) AS changes, toUInt64(sum(greatest(w, 0))) AS withdraws,
		  uniqExact(view) AS peers, max(m) AS last
		FROM (SELECT family, nlri, rd, uniqExact(session_id) - 1 AS resets, toInt64(count()) - 2 * resets AS n,
		        toInt64(countIf(withdrawn = 1)) - resets AS w, max(ts) AS m,
		        any((router_name, rib, peer_addr, peer_rd)) AS view, max(%s) AS wanted
		      FROM route_events WHERE seq >= %s AND %s
		      GROUP BY %s HAVING n >= %s)
		GROUP BY family, nlri, rd HAVING max(wanted) ORDER BY changes DESC, nlri LIMIT %d`, q.mine(only), t, in, view, q.u64(minChanges), limit)
	hashes, names := "", ""
	for i, a := range carried {
		if i > 0 {
			hashes, names = hashes+", ", names+", "
		}
		hashes, names = hashes+"cityHash64("+a.columns+")", names+"'"+a.name+"'"
	}
	// Only for those that were found: the order of changes costs memory.
	sql := fmt.Sprintf(`WITH ranked AS (%[1]s)
		SELECT r.family AS family, r.nlri AS nlri, r.rd AS rd, r.changes AS changes, r.withdraws AS withdraws, r.peers AS peers, r.last AS last,
		  s.same_path AS same_path, s.attributes AS attributes
		FROM ranked AS r LEFT JOIN (
		  SELECT family, nlri, rd, argMax(length(same), n) AS same_path, argMax(what, n) AS attributes
		  FROM (SELECT family, nlri, rd, toInt64(count()) - 2 * (uniqExact(session_id) - 1) AS n,
		          arraySort(e -> e.1, groupArray((seq, cityHash64(withdrawn, next_hop, as_path_text, as_path_asns), [%[4]s]))) AS e,
		          arrayFilter(p -> p.1.2 = p.2.2 AND p.1.3 != p.2.3, arrayZip(arrayPopBack(e), arrayPopFront(e))) AS same,
		          arrayFilter((name, i) -> arrayExists(p -> p.1.3[i] != p.2.3[i], same), [%[5]s] AS names, arrayEnumerate(names)) AS what
		        FROM route_events WHERE seq >= %[2]s AND %[6]s AND (family, nlri, rd) IN (SELECT family, nlri, rd FROM ranked)
		        GROUP BY %[3]s)
		  GROUP BY family, nlri, rd) AS s ON r.family = s.family AND r.nlri = s.nlri AND r.rd = s.rd
		ORDER BY changes DESC, nlri`, ranked, t, view, hashes, names, in)
	return fetch[Flapper](ctx, s, sql, q)
}

// AllTargets is a limit no provider reaches.
const AllTargets = 200000

// TargetUse describes where a route target appears.
type TargetUse struct {
	RouteTarget string   `ch:"rt" json:"route_target"`
	Routes      uint64   `ch:"routes" json:"routes"`
	Families    []string `ch:"families" json:"families"`
	RDs         []string `ch:"rds" json:"rds" doc:"Up to 20 route distinguishers"`
	NextHops    []string `ch:"next_hops" json:"next_hops" doc:"Up to 20 next hops"`
}

// RouteTargets lists the route targets in the live table, most used first.
func (s *Store) RouteTargets(ctx context.Context, limit int) ([]TargetUse, error) {
	return fetch[TargetUse](ctx, s, fmt.Sprintf(`SELECT toString(rt) AS rt, uniq(family, rd, nlri) AS routes,
		arraySort(groupUniqArray(toString(family))) AS families, arraySort(groupUniqArray(20)(toString(rd))) AS rds,
		arraySort(groupUniqArray(20)(toString(next_hop))) AS next_hops
		FROM rib FINAL ARRAY JOIN route_targets AS rt GROUP BY rt ORDER BY routes DESC, rt LIMIT %d`, limit), newQuery())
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
	return fetch[Member](ctx, s, sql, q)
}

// Coverage says how far history reaches.
type Coverage struct {
	Oldest time.Time `ch:"oldest" json:"oldest"`
	Events uint64    `ch:"events" json:"events"`
	Bytes  uint64    `ch:"bytes" json:"bytes"`
}

// Coverage reads metadata only, so it is cheap at any size.
func (s *Store) Coverage(ctx context.Context) (Coverage, error) {
	var out []Coverage
	err := s.selectInto(ctx, &out, `SELECT toDateTime(intDiv(min(seq), 1000000000), 'UTC') AS oldest, count() AS events,
		(SELECT sum(bytes_on_disk) FROM system.parts WHERE active AND database = currentDatabase() AND table IN ('route_events', 'route_snapshots')) AS bytes
		FROM route_events`, newQuery())
	if err != nil || len(out) == 0 {
		return Coverage{}, err
	}
	return out[0], nil
}
