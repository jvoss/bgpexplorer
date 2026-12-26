package routestore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is one change of a route. The same change on many routers is one.
type Version struct {
	ID      string    `ch:"-" json:"id" doc:"Pass as before to continue after this one"`
	Time    time.Time `ch:"t" json:"time" doc:"When the last router had changed"`
	Began   time.Time `ch:"began" json:"began" doc:"When the first router had changed"`
	Kind    string    `ch:"what" json:"kind" enum:"first,changed,again,withdrawn,back" doc:"first: nothing is known of before. again: sent once more without a difference. back: announced after a withdrawal"`
	Lasted  *float64  `ch:"lasted" json:"lasted_seconds,omitempty" doc:"How long it had been the way it was before, on the router that changed last"`
	AtLeast bool      `ch:"at_least" json:"lasted_longer,omitempty" doc:"It may have been that way for longer than lasted_seconds"`
	Routers uint64    `ch:"routers" json:"routers"`
	Names   []string  `ch:"names" json:"router_names" doc:"At most fifty"`
	Changes uint64    `ch:"changes" json:"changes" doc:"Changes in all views"`

	Seq  uint64 `ch:"last" json:"-"`
	Same uint64 `ch:"same" json:"-"`

	NewSeq uint64 `ch:"new_seq" json:"-"`
	NewKey uint64 `ch:"new_key" json:"-"`
	OldSeq uint64 `ch:"old_seq" json:"-"`
	OldKey uint64 `ch:"old_key" json:"-"`

	// The router that changed last, after and before.
	After Route  `ch:"-" json:"-"`
	Was   *Route `ch:"-" json:"-"`
}

// versionGap separates two changes that look the same. Within it, a change is
// still on its way through the network.
const versionGap = 10 * time.Second

// view is one session, table and path. Each holds a version of its own.
const view = "rd, router_name, source, rib, peer_rd, peer_addr, path_id"

// VersionID is the place of a version in the list. Changes of one moment, as
// when a session ends, differ in the second part.
type VersionID struct{ Seq, Same uint64 }

func (id VersionID) String() string { return fmt.Sprintf("%d.%d", id.Seq, id.Same) }

// ParseVersionID reads what String wrote.
func ParseVersionID(s string) (VersionID, error) {
	seq, same, _ := strings.Cut(s, ".")
	a, err := strconv.ParseUint(seq, 10, 64)
	b, err2 := strconv.ParseUint(same, 10, 64)
	if err = errors.Join(err, err2); err != nil {
		return VersionID{}, fmt.Errorf("version ID: %w", err)
	}
	return VersionID{a, b}, nil
}

// known returns the snapshot that says what routes were like before a range,
// and from when on changes must be read to go on from there. Without a snapshot
// before the range, that is everything there is, and the oldest snapshot stands
// in for the changes that are no longer kept.
func (s *Store) known(ctx context.Context, from, to time.Time) (snap, since time.Time, err error) {
	if snap, err = s.lastSnapshot(ctx, from); err != nil || !snap.IsZero() {
		return snap, opens(snap), err
	}
	q := newQuery()
	rows, err := fetch[struct {
		TS time.Time `ch:"k"`
	}](ctx, s, "SELECT ts AS k FROM keyframes WHERE ts <= "+q.time(to)+" ORDER BY ts LIMIT 1", q)
	if len(rows) > 0 {
		snap = rows[0].TS
	}
	return snap, opens(time.Time{}), err
}

// Versions compares each change of one exact route with what the same view held
// before, newest first. again asks for repetitions instead of changes.
func (s *Store) Versions(ctx context.Context, f *Filter, from, to time.Time, before VersionID, again bool, limit int) ([]Version, error) {
	snap, since, err := s.known(ctx, from, to)
	if err != nil {
		return nil, err
	}
	q := newQuery()
	key, content := f.conditions(q)
	key = append(key, content...)
	const columns = "seq, changed_at AS at, withdrawn, attr_hash AS h, key_hash AS k, peer_as, " + view
	during := q.during(since, to)
	if !snap.IsZero() {
		// A collector that was cut off delivered these after the snapshot.
		during = fmt.Sprintf("(%s OR (seq < %s AND inserted_at >= %s))", during, q.u64(nanos(since)), q.time(snap.Add(-keyframeSlack)))
	}
	rows := fmt.Sprintf(`SELECT %[1]s, 0 AS kept FROM route_events WHERE %[2]s AND %[3]s
		UNION ALL SELECT %[1]s, 1 AS kept FROM route_snapshots WHERE %[2]s AND full = 1 AND taken = %[4]s`, columns, where(key), during, q.time(snap))
	kind := "what != 'again'"
	if again {
		kind = "what = 'again'"
	}
	page := ""
	if before.Seq > 0 {
		page = " AND (last, same) < (" + q.u64(before.Seq) + ", " + q.u64(before.Same) + ")"
	}
	vs, err := fetch[Version](ctx, s, fmt.Sprintf(`SELECT max(seq) AS last, same, max(at) AS t, min(at) AS began, any(kind) AS what,
		  if(argMax(n, seq) = 1, NULL, (max(seq) - argMax(run.1, seq)) / 1e9) AS lasted, argMax(n, seq) > 1 AND argMax(run.2, seq) = 1 AS at_least,
		  uniqExact(router_name) AS routers, arraySort(groupUniqArray(50)(router_name)) AS names, count() AS changes,
		  max(seq) AS new_seq, argMax(k, seq) AS new_key, argMax(held.1, seq) AS old_seq, argMax(held.2, seq) AS old_key
		FROM (SELECT *, sum(starts) OVER (PARTITION BY same ORDER BY seq, k ROWS UNBOUNDED PRECEDING) AS part
		  FROM (SELECT *, cityHash64(kind, if(withdrawn = 1, 0, h), held.3, rd, source, rib, if(source = 'bmp' AND rib != 'loc-rib', peer_as, 0)) AS same,
		      row_number() OVER s = 1 OR seq - lagInFrame(seq) OVER s > %[2]d AS starts,
		      argMaxIf((seq, kept), (seq, k), kind != 'again') OVER (PARTITION BY %[1]s ORDER BY seq, k ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS run
		    FROM (SELECT *, multiIf(withdrawn = 1, 'withdrawn', n = 1, 'first', was_gone = 1, 'back', held.3 = h, 'again', 'changed') AS kind
		      FROM (SELECT *, row_number() OVER v AS n, lagInFrame(withdrawn) OVER v AS was_gone,
		          argMaxIf((seq, k, h), (seq, k), withdrawn = 0) OVER (PARTITION BY %[1]s ORDER BY seq, k ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS held
		        FROM (SELECT * FROM (%[3]s) ORDER BY kept LIMIT 1 BY seq, k)
		        WINDOW v AS (PARTITION BY %[1]s ORDER BY seq, k ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING))
		      WHERE NOT (withdrawn = 1 AND was_gone = 1 AND n > 1))
		    WINDOW s AS (PARTITION BY same ORDER BY seq, k ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)))
		GROUP BY same, part HAVING %[4]s AND last >= %[5]s%[6]s ORDER BY last DESC, same DESC LIMIT %[7]d`,
		view, versionGap.Nanoseconds(), rows, kind, q.u64(nanos(from)), page, limit), q)
	if err != nil || len(vs) == 0 {
		return vs, err
	}
	return vs, s.sides(ctx, f, snap, vs)
}

// sides reads the routes before and after each version.
func (s *Store) sides(ctx context.Context, f *Filter, snap time.Time, vs []Version) error {
	q := newQuery()
	key, content := f.conditions(q)
	pairs := make([]string, 0, 2*len(vs))
	for i := range vs {
		v := &vs[i]
		v.ID = VersionID{v.Seq, v.Same}.String()
		pairs = append(pairs, fmt.Sprintf("(%d, %d)", v.NewSeq, v.NewKey))
		if v.OldSeq != 0 {
			pairs = append(pairs, fmt.Sprintf("(%d, %d)", v.OldSeq, v.OldKey))
		}
	}
	var rows []struct {
		Route
		Key uint64 `ch:"key_hash"`
	}
	cond := where(append(key, content...)) + " AND (seq, key_hash) IN (" + strings.Join(pairs, ", ") + ")"
	sql := fmt.Sprintf("SELECT %[1]s, key_hash FROM route_events WHERE %[2]s UNION ALL SELECT %[1]s, key_hash FROM route_snapshots WHERE %[2]s AND full = 1 AND taken = %[3]s",
		routeColumns, cond, q.time(snap))
	if err := s.selectInto(ctx, &rows, sql, q); err != nil {
		return err
	}
	routes := make([]Route, len(rows))
	index := make(map[[2]uint64]int, len(rows))
	for i := range rows {
		routes[i] = rows[i].Route
		index[[2]uint64{rows[i].Seq, rows[i].Key}] = i
	}
	finish(routes)
	s.meanings(ctx, routes)
	for i := range vs {
		v := &vs[i]
		if at, ok := index[[2]uint64{v.NewSeq, v.NewKey}]; ok {
			v.After = routes[at]
		}
		if at, ok := index[[2]uint64{v.OldSeq, v.OldKey}]; ok && v.OldSeq != 0 {
			v.Was = &routes[at]
		}
	}
	return nil
}
