// Package testdb hands out isolated databases to integration tests.
package testdb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

func dsn(t *testing.T, env string) string {
	t.Helper()
	v := os.Getenv(env)
	if v == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set; integration tests must run in CI", env)
		}
		t.Skipf("%s is not set; run scripts/test", env)
	}
	return v
}

func name() string { return fmt.Sprintf("t_%d", time.Now().UnixNano()) }

func withDatabase(t *testing.T, raw, db string) string {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	u.Path = "/" + db
	return u.String()
}

// RoutesDSN creates an empty ClickHouse database for one test.
func RoutesDSN(t *testing.T) string {
	t.Helper()
	raw := dsn(t, "BGPX_TEST_CLICKHOUSE")
	opts, err := clickhouse.ParseDSN(raw)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	db := name()
	ctx := context.Background()
	require.NoError(t, conn.Exec(ctx, "CREATE DATABASE "+db))
	t.Cleanup(func() {
		_ = conn.Exec(ctx, "DROP DATABASE "+db+" SYNC")
		_ = conn.Close()
	})
	return withDatabase(t, raw, db)
}

// Routes returns a migrated route store backed by its own database.
func Routes(t *testing.T) *routestore.Store {
	t.Helper()
	s, err := routestore.Open(context.Background(), RoutesDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Migrate(context.Background(), routestore.Retention{Days: 30, DailySnapshots: 7, StatsDays: 60}))
	return s
}

// MetaDSN creates an empty PostgreSQL database for one test.
func MetaDSN(t *testing.T) string {
	t.Helper()
	raw := dsn(t, "BGPX_TEST_POSTGRES")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, raw)
	require.NoError(t, err)
	db := name()
	_, err = conn.Exec(ctx, "CREATE DATABASE "+db)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, "DROP DATABASE "+db+" WITH (FORCE)")
		_ = conn.Close(ctx)
	})
	return withDatabase(t, raw, db)
}

// Meta returns a migrated metadata store backed by its own database.
func Meta(t *testing.T) *metastore.Store {
	t.Helper()
	s, err := metastore.Open(context.Background(), MetaDSN(t))
	require.NoError(t, err)
	t.Cleanup(s.Close)
	require.NoError(t, s.Migrate(context.Background()))
	return s
}
