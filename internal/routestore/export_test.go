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
