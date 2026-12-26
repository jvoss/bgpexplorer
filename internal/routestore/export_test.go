package routestore

import (
	"context"
	"io/fs"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Apply runs schema files.
func (s *Store) Apply(ctx context.Context, from fs.FS) error { return s.apply(ctx, from) }

// Conn is the connection.
func (s *Store) Conn() driver.Conn { return s.conn }

// PathNumbers is what an index can find of a pattern.
var PathNumbers = pathNumbers

// OneThread makes what a query reads the same each time. Every thread reads
// ahead, which hides in a small table that a query stops early.
func OneThread(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, 1)
}
