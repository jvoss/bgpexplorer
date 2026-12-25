package routestore

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/sources"
)

// Metric is a number that routes add up to.
type Metric string

// Metrics that a monitor can watch.
const (
	MetricRoutes       Metric = "routes"
	MetricDestinations Metric = "destinations"
	MetricRouters      Metric = "routers"
	MetricOrigins      Metric = "origins"
	MetricPaths        Metric = "as_paths"
	MetricNextHops     Metric = "next_hops"
	MetricPathLength   Metric = "path_length"
	MetricUpdates      Metric = "updates"
)

var metrics = map[Metric]string{
	MetricRoutes:       "toFloat64(count())",
	MetricDestinations: "toFloat64(uniq(family, rd, nlri))",
	MetricRouters:      "toFloat64(uniq(router_name))",
	MetricOrigins:      "toFloat64(uniqIf(origin_as, origin_as != 0))",
	MetricPaths:        "toFloat64(uniq(as_path))",
	MetricNextHops:     "toFloat64(uniq(next_hop))",
	MetricPathLength:   "toFloat64(avg(as_path_length))",
}

var groupings = map[string]string{
	"all": "''", "router": "toString(router_name)", "rd": "toString(rd)",
	"peer": "if(peer_addr = '' OR peer_addr = router, toString(router_name), concat(toString(router_name), ' from ', toString(peer_addr)))",
}

const (
	maxSubjects = 5000
	rateWindow  = 5 * time.Minute
)

// ErrBadMeasure reports a metric or grouping that does not exist.
var ErrBadMeasure = errors.New("unknown metric or grouping")

// Measured is one value of a metric.
type Measured struct {
	Subject string  `ch:"subject" json:"subject" doc:"Router, peer or route distinguisher. Empty for all together"`
	Value   float64 `ch:"value" json:"value"`
}

// Measure computes a metric over the routes that match now, for each subject.
func (s *Store) Measure(ctx context.Context, f *Filter, m Metric, per string, now time.Time) ([]Measured, error) {
	group, ok := groupings[per]
	q := newQuery()
	if m == MetricUpdates && ok {
		key, content := f.conditions(q)
		conds := append(append(key, content...), q.during(now.Add(-rateWindow), now))
		return fetch[Measured](ctx, s, fmt.Sprintf("SELECT %s AS subject, count() / %f AS value FROM route_events WHERE %s GROUP BY subject ORDER BY value DESC LIMIT %d",
			group, rateWindow.Minutes(), where(conds), maxSubjects), q)
	}
	value, known := metrics[m]
	if !ok || !known {
		return nil, ErrBadMeasure
	}
	sub, err := s.state(ctx, q, f, "family, rd, nlri, router, router_name, peer_addr, origin_as, as_path, as_path_length, next_hop")
	if err != nil {
		return nil, err
	}
	having := ""
	if per != "all" {
		having = "GROUP BY subject"
	}
	return fetch[Measured](ctx, s, fmt.Sprintf("SELECT %s AS subject, ifNotFinite(%s, 0) AS value FROM (%s) %s ORDER BY value DESC LIMIT %d", group, value, sub, having, maxSubjects), q)
}

// SaveMeasured keeps what a monitor saw.
func (s *Store) SaveMeasured(ctx context.Context, monitor int64, at time.Time, vs []Measured) error {
	if len(vs) == 0 {
		return nil
	}
	b, err := s.conn.PrepareBatch(ctx, "INSERT INTO monitor_values (monitor, ts, subject, value)")
	if err != nil {
		return fmt.Errorf("save measurements: %w", err)
	}
	for _, v := range vs {
		if err := b.Append(monitor, at, v.Subject, v.Value); err != nil {
			return fmt.Errorf("save measurement: %w", err)
		}
	}
	if err := b.Send(); err != nil {
		return fmt.Errorf("save measurements: %w", err)
	}
	return nil
}

// Past is what a monitor saw of one subject before.
type Past struct {
	Subject string    `ch:"subject"`
	Then    float64   `ch:"then"`  // At the start of the window.
	Since   time.Time `ch:"since"` // When that was.
	Seen    time.Time `ch:"seen"`  // When it last was more than nothing.
}

// PastMeasured returns the oldest value within the window for each subject seen
// within a day.
func (s *Store) PastMeasured(ctx context.Context, monitor int64, now time.Time, window time.Duration) ([]Past, error) {
	q := newQuery()
	// Values come once a minute and are stored in whole seconds.
	from := q.time(now.Add(-window - 30*time.Second))
	sql := fmt.Sprintf(`SELECT subject, argMinIf(value, ts, ts >= %[1]s) AS then, minIf(ts, ts >= %[1]s) AS since, maxIf(ts, value > 0) AS seen
		FROM monitor_values WHERE monitor = %[2]s AND ts >= %[3]s AND ts < %[4]s GROUP BY subject LIMIT %[5]d`,
		from, q.arg("Int64", monitor), q.time(now.Add(-max(window, 24*time.Hour))), q.time(now), 2*maxSubjects)
	return fetch[Past](ctx, s, sql, q)
}

// ValuePoint is one value in time.
type ValuePoint struct {
	Time    time.Time `ch:"t" json:"time"`
	Subject string    `ch:"subject" json:"subject"`
	Value   float64   `ch:"value" json:"value"`
}

// MonitorValues returns the course of a monitor's largest subjects.
func (s *Store) MonitorValues(ctx context.Context, monitor int64, subject string, from, to time.Time, points int) ([]ValuePoint, error) {
	q := newQuery()
	step := max(60, int(to.Sub(from).Seconds())/max(points, 1))
	id, a, b := q.arg("Int64", monitor), q.time(from), q.time(to)
	which := fmt.Sprintf("subject IN (SELECT subject FROM monitor_values WHERE monitor = %s AND ts >= %s AND ts <= %s GROUP BY subject ORDER BY max(value) DESC LIMIT 8)", id, a, b)
	if subject != "" {
		which = "subject = " + q.str(subject)
	}
	return fetch[ValuePoint](ctx, s, fmt.Sprintf(`SELECT toStartOfInterval(ts, INTERVAL %d SECOND) AS t, subject, avg(value) AS value
		FROM monitor_values WHERE monitor = %s AND ts >= %s AND ts <= %s AND %s GROUP BY t, subject ORDER BY t, subject`, step, id, a, b, which), q)
}

// Exception is a destination whose routes are not as they should be.
type Exception struct {
	Family  string   `ch:"family"`
	RD      string   `ch:"rd"`
	NLRI    string   `ch:"nlri"`
	Routers []string `ch:"routers"`
	Count   uint64   `ch:"c"`
	ASPath  string   `ch:"path"`
	NextHop string   `ch:"hop"`
}

// Exceptions finds routes that match f but not must.
func (s *Store) Exceptions(ctx context.Context, f, must *Filter, limit int) ([]Exception, error) {
	q := newQuery()
	k1, c1 := f.conditions(q)
	k2, c2 := must.conditions(q)
	conds := append(append(k1, c1...), "NOT ("+where(append(k2, c2...))+")")
	return fetch[Exception](ctx, s, fmt.Sprintf(`SELECT toString(family) AS family, toString(rd) AS rd, nlri, arraySort(groupUniqArray(20)(toString(router_name))) AS routers,
		uniq(router_name) AS c, any(as_path) AS path, any(toString(next_hop)) AS hop
		FROM rib FINAL WHERE %s GROUP BY family, rd, nlri ORDER BY c DESC, nlri LIMIT %d`, where(conds), limit), q)
}

// Watched are the attributes whose changes a monitor can report, with how each
// is written.
var Watched = map[string]string{
	"as_path": "as_path", "origin_as": "if(origin_as = 0, '', concat('AS', toString(origin_as)))", "next_hop": "toString(next_hop)",
	"local_pref": "ifNull(toString(local_pref), '')", "med": "ifNull(toString(med), '')", "origin": "toString(origin)",
	"communities":   "arrayStringConcat(arraySort(arrayConcat(communities, large_communities)), ' ')",
	"route_targets": "arrayStringConcat(arraySort(route_targets), ' ')", "labels": "arrayStringConcat(arrayMap(x -> toString(x), labels), ' ')",
}

// Shift is a route that differs from before in an attribute.
type Shift struct {
	Family     string   `ch:"family"`
	RD         string   `ch:"rd"`
	NLRI       string   `ch:"nlri"`
	RouterName string   `ch:"router"`
	Was        bool     `ch:"was"`
	Is         bool     `ch:"is"`
	Old        []string `ch:"old"` // In the order of the attributes asked for.
	New        []string `ch:"new"`
}

// Earliest returns the time of the oldest change among those that arrived in a
// window, or the start of the window.
func (s *Store) Earliest(ctx context.Context, f *Filter, from, to time.Time) (time.Time, error) {
	q := newQuery()
	key, _ := f.conditions(q)
	rows, err := fetch[struct {
		Seq uint64 `ch:"first"`
	}](ctx, s, "SELECT min(seq) AS first FROM route_events WHERE "+where(append(key, q.stored(from, to)))+" HAVING count() > 0", q)
	if err != nil || len(rows) == 0 {
		return from, err
	}
	if t := time.Unix(0, int64(rows[0].Seq)); t.Before(from) { //nolint:gosec // a time in nanoseconds
		return t.Add(-time.Microsecond), nil
	}
	return from, nil
}

// Shifts lists the routes that match before or after, changed between the two
// times, and still differ in one of the attributes or came or went.
func (s *Store) Shifts(ctx context.Context, f *Filter, attributes []string, from, to time.Time, before, after []View, limit int) ([]Shift, error) {
	b, err := s.base(ctx, from, to)
	if err != nil {
		return nil, err
	}
	q := newQuery()
	exprs := make([]string, len(attributes))
	for i, a := range attributes {
		if exprs[i] = Watched[a]; exprs[i] == "" {
			return nil, ErrBadMeasure
		}
	}
	key, content := f.conditions(q)
	old, now := "at <= "+q.time(from)+" AND until > "+q.time(from), "until > "+q.time(to)
	if len(before) > 0 {
		old += " AND " + skip(q, before)
	}
	if len(after) > 0 {
		now += " AND " + skip(q, after)
	}
	const same = "cityHash64(family, nlri, rd, router_name, source, rib, peer_rd, peer_addr, path_id)"
	// Only what changed in between can differ. That keeps the rest of the
	// table out of the aggregation.
	changed := append(append([]string{}, key...), same+" IN (SELECT "+same+" FROM route_events WHERE "+where(append(append([]string{}, key...), q.during(from, to)))+")")
	columns := "family, nlri, rd, router_name, collector, peer_id, withdrawn, seq, prefix_addr, prefix_len, " + same + " AS same, [" + strings.Join(exprs, ", ") + "]::Array(String) AS vals, (" + where(content) + ") AS hit"
	return fetch[Shift](ctx, s, fmt.Sprintf(`SELECT family, rd, nlri, router, was, is, old, new FROM (
		SELECT toString(any(t.family)) AS family, toString(any(t.rd)) AS rd, any(t.nlri) AS nlri, toString(any(t.router_name)) AS router,
		  countIf(%[1]s) > 0 AND argMaxIf(withdrawn, (seq, at), %[1]s) = 0 AS was, countIf(%[2]s) > 0 AND argMaxIf(withdrawn, (seq, at), %[2]s) = 0 AS is,
		  argMaxIf(vals, (seq, at), %[1]s) AS old, argMaxIf(vals, (seq, at), %[2]s) AS new,
		  (was AND argMaxIf(hit, (seq, at), %[1]s)) OR (is AND argMaxIf(hit, (seq, at), %[2]s)) AS concerns
		FROM (%[3]s) AS t GROUP BY same) WHERE concerns AND (was != is OR (was AND old != new))
		ORDER BY family, rd, nlri, router LIMIT %[4]d`, old, now, history(q, columns, changed, b, to), limit), q)
}

// SaveOutside keeps what public vantage points reported.
func (s *Store) SaveOutside(ctx context.Context, us []sources.PublicUpdate) error {
	b, err := s.conn.PrepareBatch(ctx, "INSERT INTO outside_updates (ts, prefix_addr, prefix_len, withdrawn, collector, peer, peer_as, path)")
	if err != nil {
		return fmt.Errorf("save public updates: %w", err)
	}
	for i := range us {
		u := &us[i]
		if !u.Prefix.IsValid() {
			continue
		}
		w := uint8(0)
		if u.Withdrawn {
			w = 1
		}
		if err := b.Append(u.Time, mapped(u.Prefix.Addr()), uint8(u.Prefix.Bits()), w, u.Collector, u.Peer, u.PeerAS, u.Path); err != nil { //nolint:gosec // at most 128
			return fmt.Errorf("save public update: %w", err)
		}
	}
	if err := b.Send(); err != nil {
		return fmt.Errorf("save public updates: %w", err)
	}
	return nil
}

// OutsideUpdates lists what public vantage points reported about prefixes and
// everything inside them, newest first.
func (s *Store) OutsideUpdates(ctx context.Context, prefixes []netip.Prefix, from, to time.Time, limit int) ([]sources.PublicUpdate, error) {
	if len(prefixes) == 0 {
		return []sources.PublicUpdate{}, nil
	}
	q := newQuery()
	which := make([]string, len(prefixes))
	for i, p := range prefixes {
		which[i] = prefixCondition(q, p, MatchLonger)
	}
	var rows []struct {
		sources.PublicUpdate
		Addr netip.Addr `ch:"prefix_addr"`
		Len  uint8      `ch:"prefix_len"`
		Gone uint8      `ch:"withdrawn"`
	}
	if err := s.selectInto(ctx, &rows, fmt.Sprintf(`SELECT ts, prefix_addr, prefix_len, withdrawn, collector, peer, peer_as, path FROM outside_updates
		WHERE (%s) AND ts >= %s AND ts <= %s ORDER BY ts DESC, peer LIMIT %d`, strings.Join(which, " OR "), q.time(from), q.time(to), limit), q); err != nil {
		return nil, err
	}
	out := make([]sources.PublicUpdate, len(rows))
	for i := range rows {
		x := &rows[i]
		out[i] = x.PublicUpdate
		out[i].Prefix, out[i].Withdrawn = netip.PrefixFrom(x.Addr.Unmap(), int(x.Len)), x.Gone == 1
	}
	return out, nil
}

// OutsideMark sums up what vantage points reported in a stretch of time.
type OutsideMark struct {
	Time      time.Time `ch:"t" json:"time"`
	Announced uint64    `ch:"a" json:"announced"`
	Withdrawn uint64    `ch:"w" json:"withdrawn"`
	Points    uint64    `ch:"p" json:"vantage_points"`
	Origins   []uint32  `ch:"o" json:"origins"`
}

// OutsideMarks returns the course of public changes to prefixes and everything
// inside them.
func (s *Store) OutsideMarks(ctx context.Context, prefixes []netip.Prefix, from, to time.Time, points int) ([]OutsideMark, error) {
	if len(prefixes) == 0 {
		return []OutsideMark{}, nil
	}
	q := newQuery()
	which := make([]string, len(prefixes))
	for i, p := range prefixes {
		which[i] = prefixCondition(q, p, MatchLonger)
	}
	step := max(60, int(to.Sub(from).Seconds())/max(points, 1))
	return fetch[OutsideMark](ctx, s, fmt.Sprintf(`SELECT toStartOfInterval(ts, INTERVAL %d SECOND) AS t, countIf(withdrawn = 0) AS a, countIf(withdrawn = 1) AS w,
		uniq(collector, peer) AS p, arraySort(groupUniqArrayIf(20)(path[-1], notEmpty(path))) AS o
		FROM outside_updates WHERE (%s) AND ts >= %s AND ts <= %s GROUP BY t ORDER BY t`, step, strings.Join(which, " OR "), q.time(from), q.time(to)), q)
}
