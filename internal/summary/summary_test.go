package summary_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/summary"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func never[T any](t *testing.T) func(context.Context) (T, error) {
	return func(context.Context) (v T, _ error) {
		t.Helper()
		t.Error("somebody had to wait for a count")
		return v, nil
	}
}

func read[T any](t *testing.T, s *routestore.Store, name string) T {
	t.Helper()
	m, err := summary.Read(t.Context(), s, name, never[T](t))
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), m.At, time.Minute)
	return m.Value
}

func TestKeeper(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Asn: 65000, Rib: "adj-in-pre", SessionId: 1}}
	at := time.Now().Add(-time.Minute)
	f.Announce(at, "ipv4-unicast", "", "20.0.0.0/16", testdb.Path("3356 5", 3356, 5))
	f.Announce(at, "vpnv4", "1:1", "10.0.0.0/24", testdb.Targets("1:9"))
	own := []routestore.ASNs{{First: 5, Last: 5}}
	var broken error
	k := &summary.Keeper{Routes: s,
		Views: func(context.Context) ([]routestore.View, error) { return nil, broken },
		Own:   func(context.Context) ([]routestore.ASNs, error) { return own, nil }}

	// Before there is one, whoever asks first has to count.
	m, err := summary.Read(ctx, s, summary.Sizes, func(context.Context) (int, error) { return 7, nil })
	require.NoError(t, err)
	assert.Equal(t, 7, m.Value)

	broken = errors.New("no views")
	require.ErrorIs(t, k.Run(ctx, time.Now()), broken)
	assert.Len(t, read[[]routestore.TargetUse](t, s, summary.Targets), 1, "one that fails does not stop the others")
	at0, err := s.Summary(ctx, summary.Sizes, new([]routestore.FamilyCount))
	require.NoError(t, err)
	assert.True(t, at0.IsZero())

	broken = nil
	k = &summary.Keeper{Routes: s, Views: k.Views, Own: k.Own}
	require.NoError(t, k.Run(ctx, time.Now()))
	assert.Len(t, read[[]routestore.FamilyCount](t, s, summary.Sizes), 2)
	assert.Len(t, read[[]routestore.HopUse](t, s, summary.Hops("vpnv4")), 1)
	assert.Empty(t, read[[]routestore.HopUse](t, s, summary.Hops("ipv6-unicast")), "nothing is an answer too")
	assert.Equal(t, []routestore.Bucket{{Key: "16", Count: 1}, {Key: "24", Count: 1}}, read[[]routestore.Bucket](t, s, summary.Distribution(routestore.DistPrefixLength, "")))
	assert.Equal(t, []routestore.Bucket{{Key: "24", Count: 1}}, read[[]routestore.Bucket](t, s, summary.Distribution(routestore.DistPrefixLength, "vpnv4")))
	ps := read[[]routestore.OwnPrefix](t, s, summary.Own(own))
	require.Len(t, ps, 1)
	assert.Equal(t, "20.0.0.0/16", ps[0].Prefix().String())
	assert.Len(t, read[[]routestore.NeighborUse](t, s, summary.Neighbors("ipv4-unicast", own)), 1)
	read[[]routestore.Reached](t, s, summary.Beyond(own))
	assert.NotEqual(t, summary.Own(own), summary.Own(nil), "other networks are another question")

	// It pauses between two looks.
	before, err := s.Summary(ctx, summary.Sizes, new([]routestore.FamilyCount))
	require.NoError(t, err)
	require.NoError(t, k.Run(ctx, time.Now()))
	after, err := s.Summary(ctx, summary.Sizes, new([]routestore.FamilyCount))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// Every insert makes files in the database, which costs the same for one row as
// for a thousand.
func TestOneRoundWritesOnce(t *testing.T) {
	dsn, ctx := testdb.RoutesDSN(t), t.Context()
	s, err := routestore.Open(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Migrate(ctx, routestore.Retention{Days: 30, DailySnapshots: 7, StatsDays: 60}))
	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	k := &summary.Keeper{Routes: s,
		Views: func(context.Context) ([]routestore.View, error) { return nil, nil },
		Own:   func(context.Context) ([]routestore.ASNs, error) { return nil, nil }}
	require.NoError(t, k.Run(ctx, time.Now()))
	read[[]routestore.FamilyCount](t, s, summary.Sizes)
	require.NoError(t, conn.Exec(ctx, "SYSTEM FLUSH LOGS"))
	var inserts uint64
	require.NoError(t, conn.QueryRow(ctx, `SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND current_database = $1
		AND query_kind = 'Insert' AND query LIKE 'INSERT INTO summaries%'`, opts.Auth.Database).Scan(&inserts))
	assert.LessOrEqual(t, inserts, uint64(2), "a slow machine may need a second one")
	assert.Positive(t, inserts)
}

// What is due together is saved together.
func TestQuickSummariesAreDueTogether(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, x := range []struct{ done, took, want time.Duration }{
		{time.Second, 50 * time.Millisecond, time.Minute},
		{9 * time.Second, 40 * time.Millisecond, time.Minute},
		{50 * time.Second, 50 * time.Millisecond, 2 * time.Minute},
		{5 * time.Second, 100 * time.Millisecond, 2 * time.Minute},
		{5 * time.Second, 5 * time.Second, 6 * time.Minute},
	} {
		assert.Equal(t, at.Add(x.want), summary.Next(at.Add(x.done), x.took, 5*time.Minute), x)
	}
}

func TestPauseFollowsTheCost(t *testing.T) {
	for _, x := range []struct{ took, want time.Duration }{
		{10 * time.Millisecond, 15 * time.Second},
		{50 * time.Millisecond, 50 * time.Second},
		{300 * time.Millisecond, 5 * time.Minute}, // One full table.
		{30 * time.Second, 5 * time.Minute},
		{2 * time.Minute, 8 * time.Minute},
	} {
		assert.Equal(t, x.want, summary.Pause(x.took, 5*time.Minute), x.took)
	}
}
