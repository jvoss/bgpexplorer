package routestore

import (
	"context"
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
	Routers uint64    `ch:"routers" json:"routers"`
	Names   []string  `ch:"names" json:"router_names" doc:"At most fifty"`
	Changes uint64    `ch:"changes" json:"changes" doc:"Changes in all views"`

	Seq uint64 `ch:"last" json:"-"`

	NewSeq uint64 `ch:"new_seq" json:"-"`
	NewKey uint64 `ch:"new_key" json:"-"`
	OldSeq uint64 `ch:"old_seq" json:"-"`
	OldKey uint64 `ch:"old_key" json:"-"`

	// The router that changed last, after and before.
	After Route  `ch:"-" json:"-"`
	Was   *Route `ch:"-" json:"-"`
}

const (
	// versionGap separates two changes that look the same. Within it, a change
	// is still on its way through the network.
	versionGap = 10 * time.Second
	// versionReach is how far before a range the version before is looked for.
	versionReach = 7 * 24 * time.Hour
)

// view is one session, table and path. Each holds a version of its own.
const view = "router_name, source, rib, peer_rd, peer_addr, path_id"

// Versions compares each change of one exact route with what the same view held
// before, newest first. again asks for repetitions instead of changes.
func (s *Store) Versions(ctx context.Context, f *Filter, from, to time.Time, before uint64, again bool, limit int) ([]Version, error) {
	q := newQuery()
	key, content := f.conditions(q)
	conds := append(append(key, content...), q.during(from.Add(-versionReach), to))
	kind := "what != 'again'"
	if again {
		kind = "what = 'again'"
	}
	page := ""
	if before > 0 {
		page = " AND last < " + q.u64(before)
	}
	vs, err := fetch[Version](ctx, s, fmt.Sprintf(`SELECT max(seq) AS last, max(at) AS t, min(at) AS began, any(kind) AS what,
		  if(argMax(n, seq) = 1, NULL, (max(seq) - argMax(was_seq, seq)) / 1e9) AS lasted,
		  uniqExact(router_name) AS routers, arraySort(groupUniqArray(50)(router_name)) AS names, count() AS changes,
		  max(seq) AS new_seq, argMax(k, seq) AS new_key, argMax(held.1, seq) AS old_seq, argMax(held.2, seq) AS old_key
		FROM (SELECT *, sum(starts) OVER (PARTITION BY same ORDER BY seq, k ROWS UNBOUNDED PRECEDING) AS part
		  FROM (SELECT *, cityHash64(kind, if(withdrawn = 1, 0, h), held.3, source, rib, if(source = 'bmp' AND rib != 'loc-rib', peer_as, 0)) AS same,
		      row_number() OVER s = 1 OR seq - lagInFrame(seq) OVER s > %[2]d AS starts
		    FROM (SELECT *, multiIf(withdrawn = 1, 'withdrawn', n = 1, 'first', was_gone = 1, 'back', held.3 = h, 'again', 'changed') AS kind
		      FROM (SELECT seq, changed_at AS at, withdrawn, attr_hash AS h, key_hash AS k, peer_as, %[1]s, row_number() OVER v AS n,
		          lagInFrame(seq) OVER v AS was_seq, lagInFrame(withdrawn) OVER v AS was_gone,
		          argMaxIf((seq, key_hash, attr_hash), seq, withdrawn = 0) OVER (PARTITION BY %[1]s ORDER BY seq, key_hash ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS held
		        FROM route_events WHERE %[3]s
		        WINDOW v AS (PARTITION BY %[1]s ORDER BY seq, key_hash ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING))
		      WHERE NOT (withdrawn = 1 AND was_gone = 1 AND n > 1))
		    WINDOW s AS (PARTITION BY same ORDER BY seq, k ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)))
		GROUP BY same, part HAVING %[4]s AND last >= %[5]s%[6]s ORDER BY last DESC LIMIT %[7]d`,
		view, versionGap.Nanoseconds(), where(conds), kind, q.u64(nanos(from)), page, limit), q)
	if err != nil || len(vs) == 0 {
		return vs, err
	}
	return vs, s.sides(ctx, f, vs)
}

// sides reads the routes before and after each version.
func (s *Store) sides(ctx context.Context, f *Filter, vs []Version) error {
	q := newQuery()
	key, content := f.conditions(q)
	pairs := make([]string, 0, 2*len(vs))
	for i := range vs {
		v := &vs[i]
		v.ID = strconv.FormatUint(v.Seq, 10)
		pairs = append(pairs, fmt.Sprintf("(%d, %d)", v.NewSeq, v.NewKey))
		if v.OldSeq != 0 {
			pairs = append(pairs, fmt.Sprintf("(%d, %d)", v.OldSeq, v.OldKey))
		}
	}
	var rows []struct {
		Route
		Key uint64 `ch:"key_hash"`
	}
	sql := fmt.Sprintf("SELECT %s, key_hash FROM route_events WHERE %s AND (seq, key_hash) IN (%s)", routeColumns, where(append(key, content...)), strings.Join(pairs, ", "))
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
