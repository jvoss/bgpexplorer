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
