package routestore

import (
	"context"
	"fmt"
	"time"
)

// keyframeMargin is how far before a keyframe its window opens. Changes that
// reached the server late, after the keyframe was cut, are still found when
// they are younger than this.
const keyframeMargin = time.Hour

// keyframeSlack covers rows that were on their way into the table while the
// keyframe was cut.
const keyframeSlack = 15 * time.Minute

// state returns a subquery that yields the routes in effect at the filter's
// time, restricted by both kinds of condition.
func (s *Store) state(ctx context.Context, q *query, f *Filter, columns string) (string, error) {
	key, content := f.conditions(q)
	if f.At.IsZero() {
		return "SELECT " + columns + " FROM rib FINAL WHERE " + where(append(key, content...)), nil
	}
	b, err := s.base(ctx, f.At, f.At)
	if err != nil {
		return "", err
	}
	// Finding the newest row per key first, by hash, keeps wide columns out of
	// the aggregation. That makes whole-table views at a past time affordable.
	const id = "key_hash AS k, seq AS s, withdrawn AS w"
	return fmt.Sprintf(`SELECT %[1]s FROM (%[2]s) WHERE w = 0 AND until > %[4]s AND (k, s, at) IN (SELECT k, max((s, at)).1, max((s, at)).2 FROM (%[3]s) GROUP BY k)`,
		columns, history(q, columns+", "+id, append(append([]string{}, key...), content...), b, f.At), history(q, id, key, b, f.At), q.time(f.At)), nil
}

// base is what the state at a time is worked out from.
type base struct {
	snap time.Time // The last full snapshot, or zero.
	// takeovers is whether another collector's copy came into use since.
	takeovers bool
}

func (s *Store) base(ctx context.Context, at, to time.Time) (base, error) {
	snap, err := s.lastSnapshot(ctx, at)
	if err != nil {
		return base{}, err
	}
	q := newQuery()
	rows, err := fetch[struct {
		N uint64 `ch:"n"`
	}](ctx, s, "SELECT count() AS n FROM takeovers WHERE "+takeoversSince(q, snap, to), q)
	return base{snap, len(rows) > 0 && rows[0].N > 0}, err
}

func takeoversSince(q *query, snap, to time.Time) string {
	return "ts > " + q.time(opens(snap)) + " AND ts <= " + q.time(to)
}

// opens returns from when on changes count that a snapshot may lack.
func opens(snap time.Time) time.Time {
	if snap.IsZero() {
		return time.Unix(0, 0)
	}
	return snap.Add(-keyframeMargin)
}

// history returns a subquery over everything that decides the state between a
// snapshot and a later time: that snapshot, partial ones since, and changes.
// at is when each row came into effect, and until when it became void because
// another copy came into use, whatever is newer for its key.
func history(q *query, columns string, conds []string, b base, to time.Time) string {
	from := opens(b.snap)
	k, t := q.time(b.snap), q.time(to)
	if b.snap.IsZero() {
		k = q.time(from)
	}
	who := ""
	if b.takeovers {
		who = ", collector AS tc, peer_id AS tp"
	}
	late := ""
	if !b.snap.IsZero() {
		// A collector was cut off when the snapshot was taken, and delivered
		// these later. Taking a snapshot lasts a while.
		late = fmt.Sprintf(" UNION ALL SELECT %s, changed_at AS at, inserted_at AS ins%s FROM route_events WHERE %s AND seq < %s AND inserted_at >= %s",
			columns, who, where(conds), q.u64(nanos(from)), q.time(b.snap.Add(-keyframeSlack)))
	}
	rows := fmt.Sprintf(`SELECT %[1]s, changed_at AS at, inserted_at AS ins%[6]s FROM route_events WHERE %[2]s AND %[3]s%[7]s
	  UNION ALL SELECT %[1]s, taken AS at, taken AS ins%[6]s FROM route_snapshots WHERE %[2]s AND ((full = 1 AND taken = %[4]s) OR (full = 0 AND taken > %[4]s AND taken <= %[5]s))`,
		columns, where(conds), q.during(from, to), k, t, who, late)
	const never = "toDateTime64('2200-01-01 00:00:00', 6, 'UTC')"
	if !b.takeovers {
		return "SELECT * EXCEPT ins, " + never + " AS until FROM (" + rows + ")"
	}
	return fmt.Sprintf(`SELECT * EXCEPT (ins, tc, tp, given), arrayFirst(x -> x.1 > at AND x.2 > ins, arrayPushBack(given, (%[1]s, %[1]s))).1 AS until
	  FROM (%[2]s) AS r ANY LEFT JOIN (SELECT collector AS tc, peer_id AS tp, arraySort(groupArray((ts, copied))) AS given FROM takeovers WHERE %[3]s GROUP BY collector, peer_id) AS o
	  USING (tc, tp)`, never, rows, takeoversSince(q, b.snap, to))
}

// during limits changes to a time range, both ends included. Using seq rather
// than the time computed from it lets ClickHouse skip whole days.
func (q *query) during(from, to time.Time) string {
	return fmt.Sprintf("seq >= %s AND seq <= %s", q.u64(nanos(from)), q.u64(nanos(to)))
}

func nanos(t time.Time) uint64 {
	return uint64(max(0, t.UnixNano()))
}

// lastSnapshot returns when the newest full snapshot before a time was taken,
// or zero when there is none and all changes since the start must be read.
func (s *Store) lastSnapshot(ctx context.Context, at time.Time) (time.Time, error) {
	q := newQuery()
	var rows []struct {
		TS time.Time `ch:"k"`
	}
	if err := s.selectInto(ctx, &rows, "SELECT max(ts) AS k FROM keyframes WHERE ts <= "+q.time(at), q); err != nil {
		return time.Time{}, err
	}
	if len(rows) == 0 || rows[0].TS.Unix() <= 0 { // max() over no rows is the epoch.
		return time.Time{}, nil
	}
	return rows[0].TS, nil
}

// Routes returns one page of routes in key order, and the next page's cursor.
func (s *Store) Routes(ctx context.Context, f *Filter, after string, limit int) ([]Route, string, error) {
	q := newQuery()
	sub, err := s.state(ctx, q, f, routeColumns)
	if err != nil {
		return nil, "", err
	}
	page := ""
	if after != "" {
		c, err := decodeCursor(after)
		if err != nil {
			return nil, "", err
		}
		page = " AND " + c.condition(q)
	}
	sql := "SELECT * FROM (" + sub + ") WHERE 1" + page
	if f.At.IsZero() && f.Match != MatchLongest {
		// Choosing the page by key first keeps the wide columns of every other
		// match from being read. It makes broad searches several times faster.
		keys, err := s.state(ctx, q, f, sortKey)
		if err != nil {
			return nil, "", err
		}
		sql += fmt.Sprintf(" AND (%[1]s) IN (SELECT %[1]s FROM (%[2]s) WHERE 1%[3]s ORDER BY %[1]s LIMIT %[4]d)", sortKey, keys, page, limit+1)
	}
	if f.Match == MatchLongest {
		// A VRF imports into one table whatever the family or distinguisher, so
		// with route targets the longest match is taken across all of them.
		// Otherwise a VRF that a router reports is a table of its own.
		table := "PARTITION BY family, rd, " + ownTable
		if len(f.RouteTargets)+len(f.VRFs) > 0 {
			table = ""
		}
		sql = "SELECT * EXCEPT best FROM (SELECT *, max(prefix_len) OVER (" + table + ") AS best FROM (" + sql + ")) WHERE prefix_len = best"
	}
	sql += fmt.Sprintf(" ORDER BY %s LIMIT %d", sortKey, limit+1)
	var rows []Route
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeCursor(&rows[limit-1])
	}
	finish(rows)
	s.meanings(ctx, rows)
	return nonNil(rows), next, nil
}

// Totals counts matching paths and distinct destinations.
type Totals struct {
	Paths        uint64 `ch:"paths" json:"paths"`
	Destinations uint64 `ch:"destinations" json:"destinations"`
}

// Count returns totals for a filter.
func (s *Store) Count(ctx context.Context, f *Filter) (Totals, error) {
	q := newQuery()
	sub, err := s.state(ctx, q, f, "family, rd, nlri")
	if err != nil {
		return Totals{}, err
	}
	var rows []Totals
	if err := s.selectInto(ctx, &rows, "SELECT count() AS paths, least(uniq(family, rd, nlri), paths) AS destinations FROM ("+sub+")", q); err != nil {
		return Totals{}, err
	}
	if len(rows) == 0 {
		return Totals{}, nil
	}
	return rows[0], nil
}

// History returns changes, newest first. before pages backwards; after, for
// live tailing, returns only what is newer. Both are sequence numbers.
func (s *Store) History(ctx context.Context, f *Filter, from, to time.Time, before, after uint64, limit int) ([]Route, error) {
	q := newQuery()
	key, content := f.conditions(q)
	conds := append(append(key, content...), q.during(from, to))
	if before > 0 {
		conds = append(conds, "seq < "+q.u64(before))
	}
	if after > 0 {
		conds = append(conds, "seq > "+q.u64(after))
	}
	sql := fmt.Sprintf(`SELECT %s FROM route_events WHERE %s ORDER BY seq DESC LIMIT %d`, routeColumns, where(conds), limit)
	var rows []Route
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return nil, err
	}
	finish(rows)
	s.meanings(ctx, rows)
	return nonNil(rows), nil
}

// Position marks a place in insertion order.
type Position struct {
	At  time.Time
	Seq uint64
	Key uint64 // The withdrawals of a lost session share the rest.
}

// lateness is how far behind the clock a change may arrive and still be seen
// by followers. Collectors spool while the server is away.
const lateness = 48 * time.Hour

// Follow returns stored changes after a position and up to a time, oldest
// first, with the position to continue from.
func (s *Store) Follow(ctx context.Context, f *Filter, after Position, until time.Time, limit int) ([]Route, Position, error) {
	q := newQuery()
	key, content := f.conditions(q)
	at := q.time(after.At)
	conds := append(append(key, content...), "seq >= "+q.u64(nanos(after.At.Add(-lateness))),
		"inserted_at >= "+at, "(inserted_at, seq, key_hash) > ("+at+", "+q.u64(after.Seq)+", "+q.u64(after.Key)+")", "inserted_at < "+q.time(until))
	sql := fmt.Sprintf("SELECT %s, inserted_at, key_hash FROM route_events WHERE %s ORDER BY inserted_at, seq, key_hash LIMIT %d", routeColumns, where(conds), limit)
	var rows []struct {
		Route
		InsertedAt time.Time `ch:"inserted_at"`
		KeyHash    uint64    `ch:"key_hash"`
	}
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return nil, after, err
	}
	out := make([]Route, len(rows))
	next := Position{At: until}
	for i := range rows {
		out[i] = rows[i].Route
		if len(rows) == limit {
			next = Position{rows[i].InsertedAt, rows[i].Seq, rows[i].KeyHash}
		}
	}
	finish(out)
	return out, next, nil
}

// Change is a difference between two points in time.
type Change struct {
	Change     string `ch:"change" json:"change" enum:"added,removed,changed"`
	Family     string `ch:"family" json:"family"`
	NLRI       string `ch:"nlri" json:"nlri"`
	RD         string `ch:"rd" json:"rd,omitempty"`
	Collector  string `ch:"collector" json:"collector"`
	PeerID     string `ch:"peer_id" json:"peer_id"`
	RouterName string `ch:"router_name" json:"router_name"`
	PathID     uint32 `ch:"path_id" json:"path_id,omitempty"`
	OldASPath  string `ch:"old_as_path" json:"old_as_path"`
	NewASPath  string `ch:"new_as_path" json:"new_as_path"`
	OldNextHop string `ch:"old_next_hop" json:"old_next_hop"`
	NewNextHop string `ch:"new_next_hop" json:"new_next_hop"`
}

// Diff compares two points in time and reports what differs, ignoring routes
// that changed and changed back. before and after are the views on standby at
// the two times. Rows are matched by what they describe, not by collector, so
// that a change of speaker is not a difference.
func (s *Store) Diff(ctx context.Context, f *Filter, from, to time.Time, before, after []View, limit int) ([]Change, error) {
	b, err := s.base(ctx, from, to)
	if err != nil {
		return nil, err
	}
	q := newQuery()
	key, content := f.conditions(q)
	old, now := "at <= "+q.time(from)+" AND until > "+q.time(from), "until > "+q.time(to)
	if len(before) > 0 {
		old += " AND " + skip(q, before)
	}
	if len(after) > 0 {
		now += " AND " + skip(q, after)
	}
	const columns = "family, prefix_addr, prefix_len, nlri, rd, collector, peer_id, source, router_name, rib, peer_rd, peer_addr, path_id, withdrawn, seq, as_path, next_hop, attr_hash, key_hash, " +
		"cityHash64(family, nlri, rd, router_name, source, rib, peer_rd, peer_addr, path_id) AS same"
	base := "(" + history(q, columns, key, b, to) + ")"
	if len(content) > 0 {
		base += " WHERE key_hash IN (SELECT key_hash FROM (" + history(q, "key_hash", append(append([]string{}, key...), content...), b, to) + "))"
	}
	sql := fmt.Sprintf(`
	SELECT multiIf(NOT was, 'added', NOT is, 'removed', 'changed') AS change, family, nlri, rd, last_collector AS collector, last_peer AS peer_id,
	       router_name, path_id, old_as_path, new_as_path, old_next_hop, new_next_hop
	FROM (
	  SELECT any(family) AS family, any(prefix_addr) AS prefix_addr, any(prefix_len) AS prefix_len, any(nlri) AS nlri,
	         any(rd) AS rd, argMax(toString(collector), seq) AS last_collector, argMax(toString(peer_id), seq) AS last_peer, any(router_name) AS router_name, any(path_id) AS path_id,
	         countIf(%[1]s) > 0 AND argMaxIf(withdrawn, (seq, at), %[1]s) = 0 AS was,
	         countIf(%[4]s) > 0 AND argMaxIf(withdrawn, (seq, at), %[4]s) = 0 AS is,
	         argMaxIf(attr_hash, (seq, at), %[1]s) AS h1, argMaxIf(attr_hash, (seq, at), %[4]s) AS h2,
	         if(was, argMaxIf(as_path, (seq, at), %[1]s), '') AS old_as_path, if(is, argMaxIf(as_path, (seq, at), %[4]s), '') AS new_as_path,
	         if(was, argMaxIf(toString(next_hop), (seq, at), %[1]s), '') AS old_next_hop,
	         if(is, argMaxIf(toString(next_hop), (seq, at), %[4]s), '') AS new_next_hop
	  FROM %[2]s GROUP BY same
	) WHERE was != is OR (was AND is AND h1 != h2)
	ORDER BY family, prefix_addr, prefix_len, nlri, rd LIMIT %[3]d`, old, base, limit, now)
	var rows []Change
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return nil, err
	}
	return nonNil(rows), nil
}
