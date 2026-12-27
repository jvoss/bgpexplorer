package routestore

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// What a withdrawal is can be seen from its row. One that a router sent names
// only the route. One that was made here because a session ended still has the
// attributes, and the session that announced it. If the router came back and
// did not announce the route any more, one without a session follows.
const (
	bare = "(origin = '' AND next_hop = '')"
	lost = "(withdrawn = 1 AND session_id != 0 AND NOT " + bare + ")"
)

// followed is how many changes are looked at together. Most may say nothing new.
const followed = 10000

// Followed is a change that matters to whoever follows routes.
type Followed struct {
	Route
	// First says that nothing is known of the route before.
	First bool `ch:"-"`
}

// change names a row.
type change struct{ seq, key uint64 }

// before is how a change relates to what the same view held until then.
type before struct {
	Seq  uint64 `ch:"seq"`
	Key  uint64 `ch:"k"`
	Same bool   `ch:"same"` // The route was there, and no different.
	Fits bool   `ch:"fits"` // It matched the filter.
}

// Follow returns stored changes after a position and up to a time, oldest
// first, with the position to continue from and whether there may be more. It
// leaves out what a session only repeats when it ends and comes back. A
// withdrawal matches if the route did before. kind is announce, withdraw or
// empty for both.
func (s *Store) Follow(ctx context.Context, f *Filter, kind string, after Position, until time.Time, limit int) (out []Followed, next Position, more bool, err error) {
	q := newQuery()
	conds, content := f.conditions(q)
	at := q.time(after.At)
	conds = append(conds, "seq >= "+q.u64(nanos(after.At.Add(-lateness))),
		"inserted_at >= "+at, "(inserted_at, seq, key_hash) > ("+at+", "+q.u64(after.Seq)+", "+q.u64(after.Key)+")", "inserted_at < "+q.time(until), "NOT "+lost)
	if len(content) > 0 {
		conds = append(conds, "((withdrawn = 1 AND "+bare+") OR ("+where(content)+"))")
	}
	if kind != "" {
		conds = append(conds, "kind = "+q.str(kind))
	}
	page := max(limit, followed)
	sql := fmt.Sprintf("SELECT %s, inserted_at, key_hash, %s AS bare FROM route_events WHERE %s ORDER BY inserted_at, seq, key_hash LIMIT %d", routeColumns, bare, where(conds), page)
	var rows []struct {
		Route
		InsertedAt time.Time `ch:"inserted_at"`
		KeyHash    uint64    `ch:"key_hash"`
		Bare       bool      `ch:"bare"`
	}
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return nil, after, false, err
	}
	// Any filter fits a withdrawal that says no more than the route itself.
	unsure := func(i int) bool { return rows[i].Withdrawn == 1 && rows[i].Bare && len(content) > 0 }
	var withdrawn []change
	for i := range rows {
		if unsure(i) {
			withdrawn = append(withdrawn, change{rows[i].Seq, rows[i].KeyHash})
		}
	}
	matched, err := s.matched(ctx, f, withdrawn)
	if err != nil {
		return nil, after, false, err
	}
	var ask []change
	for i := range rows {
		if rows[i].Withdrawn == 0 || unsure(i) && matched[rows[i].KeyHash] {
			ask = append(ask, change{rows[i].Seq, rows[i].KeyHash})
		}
	}
	was, err := s.before(ctx, f, ask)
	if err != nil {
		return nil, after, false, err
	}
	for i := range rows {
		r := &rows[i]
		w, known := was[change{r.Seq, r.KeyHash}]
		if w.Same && r.Withdrawn == 0 || unsure(i) && !w.Fits {
			continue
		}
		out = append(out, Followed{r.Route, !known})
		if len(out) == limit {
			return finished(out), Position{r.InsertedAt, r.Seq, r.KeyHash}, true, nil
		}
	}
	if len(rows) == page {
		last := &rows[page-1]
		return finished(out), Position{last.InsertedAt, last.Seq, last.KeyHash}, true, nil
	}
	return finished(out), Position{At: until}, false, nil
}

func finished(rs []Followed) []Followed {
	for i := range rs {
		one := []Route{rs[i].Route}
		finish(one)
		rs[i].Route = one[0]
	}
	return rs
}

// before finds what was known before each change. Those with nothing before are
// missing.
func (s *Store) before(ctx context.Context, f *Filter, of []change) (map[change]before, error) {
	out := map[change]before{}
	if len(of) == 0 {
		return out, nil
	}
	first, last := span(of)
	snap, since, err := s.known(ctx, first, last)
	if err != nil {
		return nil, err
	}
	if err := s.beforeSince(ctx, f, of, snap, since, out); err != nil {
		return nil, err
	}
	var missing []change
	for _, c := range of {
		if _, ok := out[c]; !ok {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 || since.Unix() <= 0 {
		return out, nil
	}
	// A snapshot does not have what was withdrawn when it was taken.
	return out, s.beforeSince(ctx, f, missing, time.Time{}, time.Unix(0, 0), out)
}

// matched says which of the routes were ever like the filter since the last
// snapshot, by hash. Most are not. This reads no more than the columns that the
// filter names, so that the many withdrawals of a large network cost little.
func (s *Store) matched(ctx context.Context, f *Filter, of []change) (map[uint64]bool, error) {
	out := map[uint64]bool{}
	if len(of) == 0 {
		return out, nil
	}
	first, last := span(of)
	snap, since, err := s.known(ctx, first, last)
	if err != nil {
		return nil, err
	}
	q := newQuery()
	_, content := f.conditions(q)
	conds := where(append(content, q.keysOf(of)))
	sql := fmt.Sprintf("SELECT DISTINCT key_hash AS k FROM route_events WHERE %s AND %s", conds, q.during(since, last))
	if !snap.IsZero() {
		sql += fmt.Sprintf(" UNION ALL SELECT DISTINCT key_hash AS k FROM route_snapshots WHERE %s AND full = 1 AND taken = %s", conds, q.time(snap))
	}
	rows, err := fetch[struct {
		Key uint64 `ch:"k"`
	}](ctx, s, sql, q)
	for _, r := range rows {
		out[r.Key] = true
	}
	return out, err
}

// these is a list of changes. It is too long for the text of a statement.
func (q *query) these(of []change) string {
	list := make([]string, len(of))
	for i, c := range of {
		list[i] = fmt.Sprintf("(%d, %d)", c.seq, c.key)
	}
	return "(SELECT (w.1, w.2) FROM (SELECT arrayJoin(" + q.arg("Array(Tuple(UInt64, UInt64))", raw("["+strings.Join(list, ",")+"]")) + ") AS w))"
}

// keysOf picks the routes that changed.
func (q *query) keysOf(of []change) string {
	first, last := span(of)
	const key = "family, prefix_addr, prefix_len, nlri, rd"
	return fmt.Sprintf("(%[1]s) IN (SELECT %[1]s FROM route_events WHERE %[2]s AND (seq, key_hash) IN %[3]s)", key, q.during(first, last), q.these(of))
}

func span(of []change) (first, last time.Time) {
	a, b := of[0].seq, of[0].seq
	for _, c := range of {
		a, b = min(a, c.seq), max(b, c.seq)
	}
	return time.Unix(0, int64(a)), time.Unix(0, int64(b)) //nolint:gosec // nanoseconds fit until 2262
}

func (s *Store) beforeSince(ctx context.Context, f *Filter, of []change, snap, since time.Time, out map[change]before) error {
	q := newQuery()
	_, content := f.conditions(q)
	_, last := span(of)
	keys := q.keysOf(of)
	columns := fmt.Sprintf("seq, key_hash AS k, attr_hash AS h, withdrawn = 0 OR %s AS there, %s AS matched, family, nlri, %s", lost, where(content), view)
	from := fmt.Sprintf("SELECT %s, 0 AS kept FROM route_events WHERE %s AND %s", columns, keys, q.during(since, last))
	if !snap.IsZero() {
		from += fmt.Sprintf(" UNION ALL SELECT %s, 1 AS kept FROM route_snapshots WHERE %s AND full = 1 AND taken = %s", columns, keys, q.time(snap))
	}
	rows, err := fetch[before](ctx, s, fmt.Sprintf(`SELECT seq, k, toBool(had AND held = h) AS same, toBool(fitted) AS fits
		FROM (SELECT *, row_number() OVER v AS n, lagInFrame(h) OVER v AS held, lagInFrame(there) OVER v AS had, lagInFrame(matched) OVER v AS fitted
		  FROM (SELECT * FROM (%s) ORDER BY kept LIMIT 1 BY seq, k)
		  WINDOW v AS (PARTITION BY family, nlri, %s ORDER BY seq, k ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING))
		WHERE n > 1 AND (seq, k) IN %s`, from, view, q.these(of)), q)
	for _, r := range rows {
		out[change{r.Seq, r.Key}] = r
	}
	return err
}

// ClockSlack is by how much the clocks of the two databases may differ.
const ClockSlack = 10 * time.Minute

// Gone withdraws for good what an ended session left open: the router is back,
// its table is complete, and the route is not in it. The routes are withdrawn
// already. This notes that it was the router's doing.
func (s *Store) Gone(ctx context.Context, ws []Sweep, since time.Time) error {
	if len(ws) == 0 {
		return nil
	}
	q := newQuery()
	todo, views := make([]string, len(ws)), make([]View, len(ws))
	for i, w := range ws {
		todo[i] = fmt.Sprintf("(%s, %s, (%s, %d, %d))", literal(w.Collector), literal(w.PeerID), literal(w.Family), w.Before, w.Seq)
		views[i] = View{w.Collector, w.PeerID}
	}
	// By hash first, which keeps wide columns out of the aggregation.
	in := among(q, views) + " AND inserted_at >= " + q.time(since)
	return s.sweep(ctx, q, fmt.Sprintf(`INSERT INTO route_events (inserted_at, %[1]s)
		SELECT toDateTime64(nowInBlock('UTC') + 1, 6, 'UTC'), * EXCEPT (c, p, todo, last) REPLACE (last AS seq, 1 AS withdrawn, 0 AS session_id) FROM (
		  SELECT *, arrayFirst(x -> (x.1 = '' OR x.1 = family) AND session_id < x.2 AND seq < x.3, todo).3 AS last
		  FROM (SELECT %[1]s, toString(collector) AS c, toString(peer_id) AS p FROM route_events
		    WHERE %[2]s AND %[3]s AND (key_hash, seq) IN (SELECT key_hash, max(seq) FROM route_events WHERE %[2]s GROUP BY key_hash)) AS r
		  INNER JOIN (SELECT w.1 AS c, w.2 AS p, arraySort(x -> x.3, groupArray(w.3)) AS todo
		    FROM (SELECT arrayJoin(%[4]s) AS w) GROUP BY c, p) AS s USING (c, p)
		) WHERE last > 0`, storedColumns, in, lost, q.arg("Array(Tuple(String, String, Tuple(String, UInt64, UInt64)))", raw("["+strings.Join(todo, ",")+"]"))))
}

// Left is what went away with sessions that have not come back.
type Left struct {
	Router string   `ch:"router_name"`
	Routes uint64   `ch:"routes"`
	Some   []string `ch:"some"` // The first ten.
}

// LeftBy counts the matching routes that some views had when their sessions
// ended, and of which nothing was heard since. The sessions ended after since.
func (s *Store) LeftBy(ctx context.Context, f *Filter, views []View, since time.Time) ([]Left, error) {
	if len(views) == 0 {
		return nil, nil
	}
	q := newQuery()
	conds, content := f.conditions(q)
	conds = append(conds, among(q, views), "inserted_at >= "+q.time(since))
	return fetch[Left](ctx, s, fmt.Sprintf(`SELECT router_name, uniqExact(family, route, distinguisher) AS routes, arraySort(groupUniqArray(10)(route)) AS some
		FROM (SELECT any(toString(router_name)) AS router_name, any(toString(family)) AS family, any(nlri) AS route, any(toString(rd)) AS distinguisher
		  FROM route_events WHERE %s GROUP BY key_hash HAVING argMax(%s AND %s, seq))
		GROUP BY router_name ORDER BY router_name`, where(conds), lost, where(content)), q)
}
