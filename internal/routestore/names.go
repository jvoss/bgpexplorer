package routestore

import (
	"context"
	"fmt"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Name is what the routes from one router and source are to call it.
type Name struct{ Router, Source, Name string }

// Rename changes the name of routers in everything that is stored, so that a new
// name is no difference between now and the past. ClickHouse does it in the
// background, and touches only the parts that hold such a router. It can be
// repeated.
func (s *Store) Rename(ctx context.Context, names []Name) error {
	if len(names) == 0 {
		return nil
	}
	q := newQuery()
	keys, to := make([]string, len(names)), make([]string, len(names))
	for i, n := range names {
		keys[i], to[i] = literal(n.Source+"|"+n.Router), literal(n.Name)
	}
	array := func(vs []string) string { return q.arg("Array(String)", raw("["+strings.Join(vs, ",")+"]")) }
	from := array(keys)
	name := fmt.Sprintf("transform(concat(source, '|', router), %s, %s, toString(router_name))", from, array(to))
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params))
	for _, table := range []string{"rib", "route_events", "route_snapshots"} {
		sql := fmt.Sprintf("ALTER TABLE %[1]s UPDATE router_name = %[2]s WHERE has(%[3]s, concat(source, '|', router)) AND router_name != %[2]s", table, name, from)
		if err := s.conn.Exec(ctx, sql); err != nil {
			return fmt.Errorf("rename routers: %w", err)
		}
	}
	return nil
}
