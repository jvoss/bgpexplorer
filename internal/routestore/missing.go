package routestore

import (
	"context"
	"fmt"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
)

// Missing are routes that a peer does not announce any more, by the fingerprint
// that its collector has of them, as of a time.
type Missing struct {
	Collector, PeerID string
	Seq               uint64
	Keys              []uint64
}

// fingerprint is what a collector remembers of a route: routeKey in
// internal/collector computes the same.
const fingerprint = "xxHash64(concat(family, '|', rd, '|', nlri, unhex(leftPad(hex(path_id), 8, '0'))))"

// Missing withdraws such routes, all in one statement, which reads the live
// table once. The router dropped them, so they do not count as lost. What is
// newer stays, and repeating it is harmless. Those of peers whose view another
// collector covers go from the live table only.
func (s *Store) Missing(ctx context.Context, ms []Missing, covered bool) error {
	if len(ms) == 0 {
		return nil
	}
	keys, err := ext.NewTable("missing", ext.Column("n", "UInt32"), ext.Column("k", "UInt64"))
	if err != nil {
		return fmt.Errorf("prepare missing routes: %w", err)
	}
	q := newQuery()
	list, views := make([]string, len(ms)), make([]View, len(ms))
	for i, m := range ms {
		list[i] = fmt.Sprintf("(%d, %s, %s, %d)", i, literal(m.Collector), literal(m.PeerID), m.Seq)
		views[i] = View{m.Collector, m.PeerID}
		for _, k := range m.Keys {
			if err := keys.Append(uint32(i), k); err != nil {
				return fmt.Errorf("prepare missing routes: %w", err)
			}
		}
	}
	table, extra, when := "route_events", "inserted_at, ", "toDateTime64(nowInBlock('UTC') + 1, 6, 'UTC'), "
	if covered {
		table, extra, when = "rib", "", ""
	}
	return s.sweep(clickhouse.Context(ctx, clickhouse.WithExternalTable(keys)), q, fmt.Sprintf(`INSERT INTO %[1]s (%[2]s%[4]s)
		SELECT %[3]s* EXCEPT (c, p, k, times, due) REPLACE (due AS seq, 1 AS withdrawn, 0 AS session_id) FROM (
		  SELECT *, arrayFirst(x -> x > seq, times) AS due
		  FROM (SELECT %[4]s, toString(collector) AS c, toString(peer_id) AS p, %[5]s AS k FROM rib FINAL WHERE %[6]s) AS r
		  INNER JOIN (SELECT w.2 AS c, w.3 AS p, k, arraySort(groupArray(w.4)) AS times
		    FROM missing INNER JOIN (SELECT arrayJoin(%[7]s) AS w, w.1 AS n) AS x USING (n) GROUP BY c, p, k) AS m USING (c, p, k)
		) WHERE due > 0`, table, extra, when, storedColumns, fingerprint, among(q, views),
		q.arg("Array(Tuple(UInt32, String, String, UInt64))", raw("["+strings.Join(list, ",")+"]"))))
}

// TableCount compares the size of a table with what its collector says.
type TableCount struct {
	View
	Told    uint64 // By the collector, at some time.
	Same    uint64 // Routes that are here and did not change since then.
	Changed uint64 // Routes that did.
}

// CountTables counts the routes of some peers. Those whose collector has not
// said anything are missing.
func (s *Store) CountTables(ctx context.Context, of []View) ([]TableCount, error) {
	if len(of) == 0 {
		return nil, nil
	}
	type row struct {
		Collector string `ch:"c"`
		PeerID    string `ch:"p"`
		Seq       uint64 `ch:"at"`
		N         uint64 `ch:"n"`
	}
	q := newQuery()
	told, err := fetch[row](ctx, s, `SELECT toString(collector) AS c, peer_id AS p, max(seq) AS at, sumIf(routes, seq = newest) AS n
		FROM (SELECT *, max(seq) OVER (PARTITION BY collector, peer_id) AS newest FROM table_sizes FINAL WHERE `+among(q, of)+`) GROUP BY c, p`, q)
	if err != nil || len(told) == 0 {
		return nil, err
	}
	out, at := make([]TableCount, len(told)), map[View]int{}
	list, views := make([]string, len(told)), make([]View, len(told))
	for i, t := range told {
		views[i] = View{t.Collector, t.PeerID}
		out[i], at[views[i]] = TableCount{View: views[i], Told: t.N}, i
		list[i] = fmt.Sprintf("(%s, %s, %d)", literal(t.Collector), literal(t.PeerID), t.Seq)
	}
	// In this order: a route that changes in between counts as both, and not as none.
	for _, x := range []struct {
		from, count, when string
		to                func(*TableCount) *uint64
	}{
		{"rib FINAL", "count()", "<=", func(c *TableCount) *uint64 { return &c.Same }},
		{"rib", "uniqExact(key_hash)", ">", func(c *TableCount) *uint64 { return &c.Changed }},
	} {
		q := newQuery()
		rows, err := fetch[row](ctx, s, fmt.Sprintf(`SELECT c, p, %[1]s AS n, any(told) AS at
			FROM (SELECT toString(collector) AS c, toString(peer_id) AS p, seq, key_hash FROM %[2]s WHERE %[3]s) AS r
			INNER JOIN (SELECT w.1 AS c, w.2 AS p, w.3 AS told FROM (SELECT arrayJoin(%[4]s) AS w)) AS t USING (c, p)
			WHERE seq %[5]s told GROUP BY c, p`, x.count, x.from, among(q, views),
			q.arg("Array(Tuple(String, String, UInt64))", raw("["+strings.Join(list, ",")+"]")), x.when), q)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			*x.to(&out[at[View{r.Collector, r.PeerID}]]) = r.N
		}
	}
	return out, nil
}
