package routestore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func TestSizesComeFromTheNewestReport(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	at := time.Now().Truncate(time.Second).Add(-time.Hour)
	seq := func(minute int) uint64 { return uint64(at.Add(time.Duration(minute) * time.Minute).UnixNano()) }
	save := func(collector string, minute int, sizes ...routestore.Size) {
		t.Helper()
		require.NoError(t, s.SaveSizes(ctx, collector, seq(minute), sizes))
	}
	counted := func() map[string]uint64 {
		t.Helper()
		at = at.Add(time.Minute)
		require.NoError(t, s.SampleCounts(ctx, at, nil))
		ps, err := s.PeerCounts(ctx)
		require.NoError(t, err)
		out := map[string]uint64{}
		for _, p := range ps {
			out[p.Collector+" "+p.PeerID+" "+p.Family] = p.Routes
		}
		return out
	}
	save("c1", 2, routestore.Size{PeerID: "a"}, routestore.Size{PeerID: "a", Family: "vpnv4", Routes: 7}, routestore.Size{PeerID: "b"}, routestore.Size{PeerID: "b", Family: "vpnv4", Routes: 3})
	save("c2", 2, routestore.Size{PeerID: "a"}, routestore.Size{PeerID: "a", Family: "vpnv4", Routes: 7})
	assert.Equal(t, map[string]uint64{"c1 a vpnv4": 7, "c1 b vpnv4": 3, "c2 a vpnv4": 7}, counted())
	// A report that waited on the disk of the collector is too late. A family can
	// end, and a peer that is not in the report has not been heard of yet.
	save("c1", 1, routestore.Size{PeerID: "a"}, routestore.Size{PeerID: "a", Family: "vpnv4", Routes: 99})
	save("c1", 3, routestore.Size{PeerID: "a"}, routestore.Size{PeerID: "a", Family: "vpnv6", Routes: 1})
	assert.Equal(t, map[string]uint64{"c1 a vpnv6": 1, "c1 b vpnv4": 3, "c2 a vpnv4": 7}, counted())
	save("c1", 4, routestore.Size{PeerID: "b"})
	assert.Equal(t, map[string]uint64{"c1 a vpnv6": 1, "c2 a vpnv4": 7}, counted())
	require.NoError(t, s.Purge(ctx, "c1", nil, time.Now()))
	assert.Equal(t, map[string]uint64{"c2 a vpnv4": 7}, counted())
}

func TestSummaries(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	var got []string
	at, err := s.Summary(ctx, "it's", &got)
	require.NoError(t, err)
	assert.True(t, at.IsZero())
	now := time.Now().Truncate(time.Millisecond).UTC()
	require.NoError(t, s.SaveSummary(ctx, "it's", now, []string{"new"}))
	require.NoError(t, s.SaveSummary(ctx, "it's", now.Add(-time.Minute), []string{"old"}))
	at, err = s.Summary(ctx, "it's", &got)
	require.NoError(t, err)
	assert.Equal(t, now, at.UTC())
	assert.Equal(t, []string{"new"}, got)
	require.Error(t, s.SaveSummary(ctx, "x", now, func() {}))
	var wrong int
	_, err = s.Summary(ctx, "it's", &wrong)
	require.Error(t, err)
}

func TestOneReadCountsAllFamilies(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Rib: "adj-in-pre", SessionId: 1}}
	at := time.Now().Add(-time.Minute)
	for i := range 3 {
		f.Announce(at, "ipv4-unicast", "", fmt.Sprintf("20.%d.0.0/16", i), testdb.Path("1 2", 1, 2))
	}
	f.Announce(at, "vpnv4", "1:1", "10.0.0.0/24", testdb.Path("1 2", 1, 2), testdb.Targets("1:9"))
	f.Announce(at, "vpnv4", "1:1", "10.0.1.0/24", testdb.Path("1 3", 1, 3), testdb.Targets("1:9"))
	for _, d := range []routestore.Distribution{routestore.DistOriginAS, routestore.DistTransitAS, routestore.DistNextHop, routestore.DistCommunity, routestore.DistRouteTarget,
		routestore.DistPrefixLength, routestore.DistPathLength, routestore.DistEVPNType, routestore.DistVNI, routestore.DistNeighborAS} {
		all, err := s.Distributions(routestore.Background(ctx), d, 200)
		require.NoError(t, err)
		for _, family := range []string{"", "ipv4-unicast", "vpnv4"} {
			one, err := s.Distribution(ctx, d, family, "", 200)
			require.NoError(t, err)
			assert.ElementsMatch(t, one, all[family], "%s %s", d, family)
		}
	}
	_, err := s.Distributions(ctx, "nonsense", 1)
	require.Error(t, err)
	hops, err := s.AllHopUses(ctx)
	require.NoError(t, err)
	for _, family := range []string{"ipv4-unicast", "vpnv4"} {
		one, err := s.HopUses(ctx, family)
		require.NoError(t, err)
		assert.NotEmpty(t, one)
		assert.Equal(t, one, hops[family])
	}
}

// Detection runs twice a minute, so it must not read millions of routes to find
// a handful.
func TestDetectionReadsByKey(t *testing.T) {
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
	require.NoError(t, conn.Exec(ctx, `INSERT INTO rib (seq, collector, peer_id, rib, family, prefix_addr, prefix_len, nlri)
		SELECT number + 1, 'c1', 'p1', 'adj-in-pre', 'ipv4-unicast', toIPv6(concat('::ffff:', IPv4NumToString(toUInt32(335544320 + number * 256)))), 24, toString(number) FROM numbers(500000)`))
	now := time.Now()
	_, err = s.LostDefaults(ctx, now.Add(-time.Minute), now)
	require.NoError(t, err)
	_, err = s.RDTargets(ctx)
	require.NoError(t, err)
	require.NoError(t, conn.Exec(ctx, "SYSTEM FLUSH LOGS"))
	var most uint64
	require.NoError(t, conn.QueryRow(ctx, "SELECT max(read_rows) FROM system.query_log WHERE type = 'QueryFinish' AND current_database = $1 AND query_kind = 'Select' AND has(tables, concat($1, '.rib'))", opts.Auth.Database).Scan(&most))
	assert.Less(t, most, uint64(50_000))
}
