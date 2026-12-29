package routestore_test

import (
	"fmt"
	"net/netip"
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

func TestRouterCountsAreTheNewest(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	at := time.Now().Truncate(time.Second)
	save := func(ago time.Duration, collector string, counts ...routestore.RouterCount) {
		t.Helper()
		require.NoError(t, s.SaveRouterCounts(ctx, collector, uint64(at.Add(-ago).UnixNano()), counts))
	}
	save(time.Minute, "c1", routestore.RouterCount{PeerID: "a", Kind: "rejected", Value: 2}, routestore.RouterCount{PeerID: "a", Kind: "used", Value: 1})
	save(time.Hour, "c1", routestore.RouterCount{PeerID: "a", Kind: "rejected", Value: 1}) // Late.
	save(0, "c1", routestore.RouterCount{PeerID: "a", Kind: "rejected", Value: 3})
	save(0, "c1", routestore.RouterCount{PeerID: "b", Kind: "rejected", Value: 4})
	save(0, "c2", routestore.RouterCount{PeerID: "a", Kind: "rejected", Value: 5})
	got, err := s.RouterCounts(ctx, []routestore.View{{Collector: "c1", PeerID: "a"}, {Collector: "c2", PeerID: "b"}})
	require.NoError(t, err)
	require.Len(t, got, 1, "a kind that the router stopped to count is gone")
	assert.Equal(t, uint64(3), got[0].Value)
	assert.WithinDuration(t, at, got[0].At, time.Second)
	got, err = s.RouterCounts(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestWhatRoutersDroppedOverTime(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	at := time.Now().Truncate(time.Hour).Add(-time.Hour)
	save := func(minute int, collector, peer, kind string, value uint64) {
		t.Helper()
		seq := uint64(at.Add(time.Duration(minute) * time.Minute).UnixNano())
		require.NoError(t, s.SaveRouterCounts(ctx, collector, seq, []routestore.RouterCount{{PeerID: peer, Kind: kind, Value: value}, {PeerID: peer, Kind: "table", Value: 9}}))
	}
	view := routestore.View{Collector: "c1", PeerID: "a"}
	drops := func(views ...routestore.View) []routestore.DropPoint {
		t.Helper()
		ps, err := s.Drops(ctx, routestore.SeriesFilter{Views: views, From: at, To: at.Add(30 * time.Minute), Step: 10 * time.Minute})
		require.NoError(t, err)
		return ps
	}
	save(1, "c1", "a", "table", 5)
	assert.Empty(t, drops(view), "it counts no drops")
	for minute, n := range map[int]uint64{1: 100, 5: 107, 11: 110, 12: 2, 13: 6} { // At 12 the router started anew.
		save(minute, "c1", "a", "rejected", n)
	}
	save(5, "c1", "a", "rejected", 107) // Sent again.
	save(1, "c1", "b", "as-loop", 1)
	save(2, "c1", "b", "as-loop", 4)
	save(1, "c2", "a", "rejected", 1)
	save(2, "c2", "a", "rejected", 1000)
	got := drops(view, routestore.View{Collector: "c1", PeerID: "b"})
	require.Len(t, got, 3, "with the intervals in which nothing happened")
	assert.Equal(t, []uint64{7, 9, 0}, []uint64{got[0].Rejected, got[1].Rejected, got[2].Rejected}, "the total at the start is from before")
	assert.Equal(t, uint64(3), got[0].ASLoops)
	assert.True(t, at.Equal(got[0].Time))
	assert.Empty(t, drops(routestore.View{Collector: "c9", PeerID: "a"}))
}

func TestSummaries(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	var got []string
	at, err := s.Summary(ctx, "it's", &got)
	require.NoError(t, err)
	assert.True(t, at.IsZero())
	now := time.Now().Truncate(time.Millisecond).UTC()
	require.NoError(t, s.SaveSummaries(ctx, routestore.Summary{Name: "it's", At: now, Value: []string{"new"}}))
	require.NoError(t, s.SaveSummaries(ctx, routestore.Summary{Name: "it's", At: now.Add(-time.Minute), Value: []string{"old"}}))
	at, err = s.Summary(ctx, "it's", &got)
	require.NoError(t, err)
	assert.Equal(t, now, at.UTC())
	assert.Equal(t, []string{"new"}, got)
	require.NoError(t, s.SaveSummaries(ctx))
	require.Error(t, s.SaveSummaries(ctx, routestore.Summary{Name: "x", At: now, Value: func() {}}))
	require.Error(t, s.SaveSummaries(ctx, routestore.Summary{Name: "x", At: now, Value: func() {}}, routestore.Summary{Name: "y", At: now, Value: []string{"kept"}}))
	at, err = s.Summary(ctx, "y", &got)
	require.NoError(t, err)
	assert.Equal(t, now, at.UTC())
	assert.Equal(t, []string{"kept"}, got, "one that cannot be written does not keep the others out")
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

// big is a store with half a million routes of one router, and a look at how many
// rows of the live table a query reads.
func big(t *testing.T) (s *routestore.Store, reads func(func()) uint64) {
	t.Helper()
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
	require.NoError(t, conn.Exec(ctx, `INSERT INTO rib (seq, collector, peer_id, source, router, router_name, rib, family, prefix_addr, prefix_len, nlri, as_path_asns, origin_as, next_hop, communities, large_communities, ext_communities)
		SELECT number + 1, 'c1', 'p1', 'bgp', '10.0.0.1', 'rr1', 'adj-in-pre', 'ipv4-unicast', toIPv6(concat('::ffff:', IPv4NumToString(toUInt32(335544320 + number * 256)))), 24,
		  concat(IPv4NumToString(toUInt32(335544320 + number * 256)), '/24'), [174, if(number = 300000, 64999, 3356), 100000 + intDiv(number, 10)], 100000 + intDiv(number, 10),
		  if(number = 300000, '10.9.9.9', '10.0.0.1'), ['174:1', if(number = 300000, '64999:1', '174:2')], [if(number = 300000, '64999:1:1', '174:1:1')], [if(number = 300000, 'color:9', 'color:1')]
		FROM numbers(500000)`))
	return s, func(f func()) (most uint64) {
		t.Helper()
		var from string
		require.NoError(t, conn.QueryRow(ctx, "SELECT toString(now64(6))").Scan(&from))
		f()
		require.NoError(t, conn.Exec(ctx, "SYSTEM FLUSH LOGS"))
		require.NoError(t, conn.QueryRow(ctx, `SELECT max(read_rows) FROM system.query_log WHERE type = 'QueryFinish' AND current_database = $1 AND query_kind = 'Select'
			AND event_time_microseconds >= toDateTime64($2, 6) AND has(tables, concat($1, '.rib'))`, opts.Auth.Database, from).Scan(&most))
		return most
	}
}

// Detection runs twice a minute, so it must not read millions of routes to find
// a handful.
func TestDetectionReadsByKey(t *testing.T) {
	s, reads := big(t)
	assert.Less(t, reads(func() {
		now := time.Now()
		_, err := s.LostDefaults(t.Context(), now.Add(-time.Minute), now)
		require.NoError(t, err)
		_, err = s.RDTargets(t.Context())
		require.NoError(t, err)
	}), uint64(50_000))
}

// Looking up routes is live, so it must be quick in a table of any size: by what
// is rare, and for the first page of what is not.
func TestSearchesReadLittle(t *testing.T) {
	s, reads := big(t)
	ctx := routestore.OneThread(t.Context())
	origin := uint32(130000)
	for name, x := range map[string]struct {
		f     routestore.Filter
		paths int
	}{
		"everything":      {routestore.Filter{}, 50},
		"a family":        {routestore.Filter{Families: []string{"ipv4-unicast"}}, 50},
		"a common AS":     {routestore.Filter{ASNs: []uint32{174}}, 50},
		"a rare AS":       {routestore.Filter{ASNs: []uint32{64999}}, 1},
		"an origin":       {routestore.Filter{OriginAS: &origin}, 10},
		"a path":          {routestore.Filter{ASPath: "^174 64999 .*$"}, 1},
		"end of a path":   {routestore.Filter{ASPath: " 130000$"}, 10},
		"end of a number": {routestore.Filter{ASPath: "30000$"}, 10},
		"a next hop":      {routestore.Filter{NextHop: "10.9.9.9"}, 1},
		"a community":     {routestore.Filter{Communities: []string{"64999:1"}}, 1},
		"a large one":     {routestore.Filter{Communities: []string{"64999:1:1"}}, 1},
		"an extended one": {routestore.Filter{Communities: []string{"color:9"}}, 1},
	} {
		most := reads(func() {
			ds, _, err := s.Destinations(ctx, &x.f, "", 50)
			require.NoError(t, err)
			assert.Len(t, ds, x.paths, name)
			rs, _, err := s.Routes(ctx, &x.f, "", 50)
			require.NoError(t, err)
			assert.Len(t, rs, x.paths, name)
		})
		assert.Less(t, most, uint64(250_000), name)
	}
}

// What a pattern asks for beyond doubt narrows the search. What it does not
// must not hide a route.
func TestNumbersOfAPattern(t *testing.T) {
	for pattern, want := range map[string][]uint32{
		"^174 3356 .*$":       {174, 3356},
		" 13335$":             {13335},
		`\b174\b`:             {174},
		"^174 .* 13335$":      {174, 13335},
		"13335$":              nil, // Also the end of 113335.
		"174":                 nil,
		"^174":                nil,
		"^174( 3356)? 5$":     {5},
		"^(174|3356) 5$":      {5},
		"^17[0-9] 5$":         {5},
		" 174* ":              nil,
		" 174 | 3356 ":        nil,
		"^(?i:174 )":          {174},
		`\{1,2\}`:             {1, 2},
		" 99999999999999999 ": nil,
		"(":                   nil,
	} {
		assert.Equal(t, want, routestore.PathNumbers(pattern), pattern)
	}
}

// Destinations are estimated, because an exact count of millions takes much
// memory. There cannot be more of them than paths, though.
func TestNoMoreDestinationsThanPaths(t *testing.T) {
	s, _ := big(t)
	for bits := 6; bits <= 9; bits++ {
		for n := range 4 {
			in := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(20 + n)}), bits).Masked()
			c, err := s.Count(t.Context(), &routestore.Filter{Prefix: in, Match: routestore.MatchLonger})
			require.NoError(t, err)
			assert.LessOrEqual(t, c.Destinations, c.Paths, in)
			assert.InEpsilon(t, c.Paths, c.Destinations, 0.02, in)
		}
	}
	fs, err := s.Families(t.Context(), nil)
	require.NoError(t, err)
	assert.LessOrEqual(t, fs[0].Destinations, fs[0].Paths)
}
