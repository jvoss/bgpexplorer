package routestore_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var peerA = &pb.Peer{Id: "peer-a", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1", Asn: 65000, Rib: "adj-in-pre", SessionId: 100}

type routeOpt func(*pb.Route, *pb.Attributes)

// batch builds single-route batches at chosen times.
type feeder struct {
	t   *testing.T
	s   *routestore.Store
	seq uint64
}

func (f *feeder) put(at time.Time, p *pb.Peer, family, rd, prefix string, withdrawn bool, opts ...routeOpt) {
	f.t.Helper()
	f.seq++
	r := &pb.Route{Seq: uint64(at.UnixNano()) + f.seq, Family: family, Rd: rd, Nlri: prefix, Withdrawn: withdrawn}
	if pfx, err := netip.ParsePrefix(prefix); err == nil {
		r.Addr, r.PrefixLen = pfx.Addr().AsSlice(), uint32(pfx.Bits())
	}
	a := &pb.Attributes{Origin: "igp", AsPath: "65001 65002", AsPathAsns: []uint32{65001, 65002}, AsPathLength: 2, OriginAs: 65002, NextHop: "192.0.2.1", Hash: 1}
	for _, o := range opts {
		o(r, a)
	}
	b := &pb.Batch{BootId: 1, Seq: f.seq, Peers: []*pb.Peer{p}, Routes: []*pb.Route{r}}
	if !withdrawn {
		b.Attributes = []*pb.Attributes{a}
	}
	require.NoError(f.t, f.s.Insert(f.t.Context(), "col-1", b, nil))
}

func path(text string, hash uint64, asns ...uint32) routeOpt {
	return func(_ *pb.Route, a *pb.Attributes) {
		a.AsPath, a.AsPathAsns, a.OriginAs, a.Hash = text, asns, asns[len(asns)-1], hash
	}
}

func rts(v ...string) routeOpt {
	return func(_ *pb.Route, a *pb.Attributes) { a.RouteTargets = v }
}

func nlris(rs []routestore.Route) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.NLRI)
	}
	return out
}

func list(t *testing.T, s *routestore.Store, f routestore.Filter) []routestore.Route {
	t.Helper()
	rs, _, err := s.Routes(t.Context(), &f, "", 1000)
	require.NoError(t, err)
	return rs
}

func TestFilters(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	now := time.Now().Add(-time.Minute)
	f.put(now, peerA, "ipv4-unicast", "", "0.0.0.0/0", false, func(_ *pb.Route, a *pb.Attributes) { a.Other = []string{"type 99 [c0]: 0xdead"} })
	f.put(now, peerA, "ipv4-unicast", "", "10.0.0.0/8", false)
	f.put(now, peerA, "ipv4-unicast", "", "10.1.0.0/16", false, path("65001 65009", 2, 65001, 65009))
	f.put(now, peerA, "ipv4-unicast", "", "10.1.2.0/24", false, func(_ *pb.Route, a *pb.Attributes) {
		a.Communities, a.LargeCommunities, a.ExtCommunities = []string{"65000:1"}, []string{"65000:1:1"}, []string{"color:5"}
		m := uint32(0)
		a.Med = &m
	})
	f.put(now, peerA, "ipv6-unicast", "", "::/0", false)
	f.put(now, peerA, "ipv6-unicast", "", "2001:db8::/32", false)
	f.put(now, peerA, "vpnv4", "65000:1", "10.1.0.0/16", false, rts("65000:100"))
	f.put(now, peerA, "vpnv4", "65000:2", "10.1.2.0/24", false, rts("65000:200", "65000:300"))
	f.put(now, peerA, "l2vpn-evpn", "65000:3", "[2]:[0]:[48]:[00:50:56:00:00:01]:[32]:[10.1.2.3]", false, rts("65000:100"), func(r *pb.Route, a *pb.Attributes) {
		r.Addr, r.PrefixLen, r.Labels = []byte{10, 1, 2, 3}, 32, []uint32{10010}
		r.Evpn = &pb.Evpn{RouteType: 2, Mac: "00:50:56:00:00:01", Esi: "00:11"}
		a.Encapsulation = "vxlan"
	})
	f.put(now, peerA, "l2vpn-vpls", "", `it's "odd"\`+"\t", false)

	v4 := []string{"ipv4-unicast"}
	pfx := netip.MustParsePrefix
	u32 := func(v uint32) *uint32 { return &v }
	cases := map[string]struct {
		f    routestore.Filter
		want []string
	}{
		"exact":          {routestore.Filter{Families: v4, Prefix: pfx("10.0.0.0/8")}, []string{"10.0.0.0/8"}},
		"longer":         {routestore.Filter{Families: v4, Prefix: pfx("10.0.0.0/8"), Match: routestore.MatchLonger}, []string{"10.0.0.0/8", "10.1.0.0/16", "10.1.2.0/24"}},
		"covers":         {routestore.Filter{Families: v4, Prefix: pfx("10.1.2.3/32"), Match: routestore.MatchCovers}, []string{"0.0.0.0/0", "10.0.0.0/8", "10.1.0.0/16", "10.1.2.0/24"}},
		"longest":        {routestore.Filter{Families: v4, Prefix: pfx("10.1.2.3/32"), Match: routestore.MatchLongest}, []string{"10.1.2.0/24"}},
		"v6 default":     {routestore.Filter{Prefix: pfx("2001:db9::1/128"), Match: routestore.MatchLongest}, []string{"::/0"}},
		"v4 not in v6":   {routestore.Filter{Prefix: pfx("::/0"), Match: routestore.MatchExact}, []string{"::/0"}},
		"vrf longest":    {routestore.Filter{RouteTargets: []string{"65000:100"}, Prefix: pfx("10.1.2.3/32"), Match: routestore.MatchLongest}, []string{"[2]:[0]:[48]:[00:50:56:00:00:01]:[32]:[10.1.2.3]"}},
		"route targets":  {routestore.Filter{Families: []string{"vpnv4"}, RouteTargets: []string{"65000:300", "65000:100"}}, []string{"10.1.0.0/16", "10.1.2.0/24"}},
		"rd":             {routestore.Filter{RD: "65000:2"}, []string{"10.1.2.0/24"}},
		"exclude rd":     {routestore.Filter{Families: []string{"vpnv4"}, ExcludeRDs: []string{"65000:2"}}, []string{"10.1.0.0/16"}},
		"med compared":   {routestore.Filter{Numbers: []routestore.Comparison{{Column: "med", Op: "<", Value: 5}}}, []string{"10.1.2.0/24"}},
		"path length":    {routestore.Filter{Numbers: []routestore.Comparison{{Column: "pathlen", Op: ">", Value: 50}}}, []string{}},
		"encapsulation":  {routestore.Filter{Texts: map[string]string{"encap": "vxlan"}}, []string{"[2]:[0]:[48]:[00:50:56:00:00:01]:[32]:[10.1.2.3]"}},
		"has med":        {routestore.Filter{Present: []string{"med", "large"}}, []string{"10.1.2.0/24"}},
		"raw attribute":  {routestore.Filter{Raw: []routestore.RawAttribute{{Type: 99}}}, []string{"0.0.0.0/0"}},
		"raw value":      {routestore.Filter{Raw: []routestore.RawAttribute{{Type: 99, Hex: "ad"}}}, []string{"0.0.0.0/0"}},
		"raw other":      {routestore.Filter{Raw: []routestore.RawAttribute{{Type: 99, Hex: "c0"}}}, []string{}},
		"raw other type": {routestore.Filter{Raw: []routestore.RawAttribute{{Type: 9}}}, []string{}},
		"origin":         {routestore.Filter{OriginAS: u32(65009)}, []string{"10.1.0.0/16"}},
		"asn in path":    {routestore.Filter{ASNs: []uint32{65001, 65009}}, []string{"10.1.0.0/16"}},
		"path regex":     {routestore.Filter{ASPath: "^65001 65009$"}, []string{"10.1.0.0/16"}},
		"communities":    {routestore.Filter{Communities: []string{"65000:1", "65000:1:1", "color:5"}}, []string{"10.1.2.0/24"}},
		"mac":            {routestore.Filter{MAC: "00:50:56:00:00:01", EVPNType: 2, ESI: "00:11", Label: u32(10010)}, []string{"[2]:[0]:[48]:[00:50:56:00:00:01]:[32]:[10.1.2.3]"}},
		"router name":    {routestore.Filter{Router: "rr1", Families: []string{"ipv6-unicast"}, NextHop: "192.0.2.1", RIB: "adj-in-pre", PeerID: "peer-a", Collector: "col-1"}, []string{"::/0", "2001:db8::/32"}},
		"hostile string": {routestore.Filter{NLRI: `it's "odd"\` + "\t"}, []string{`it's "odd"\` + "\t"}},
		"injection":      {routestore.Filter{NLRI: "' OR 1=1 --"}, []string{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, c.want, nlris(list(t, s, c.f)))
			// The time machine has to answer the same as the live table.
			c.f.At = time.Now()
			assert.Equal(t, c.want, nlris(list(t, s, c.f)))
		})
	}

	r := list(t, s, routestore.Filter{Families: v4, Prefix: pfx("10.1.2.0/24")})[0]
	assert.Equal(t, "10.1.2.0/24", r.Prefix)
	require.NotNil(t, r.MED)
	assert.Zero(t, *r.MED)
	assert.Nil(t, r.LocalPref)
	assert.NotNil(t, r.ClusterList)

	_, _, err := s.Routes(t.Context(), &routestore.Filter{ASPath: "("}, "", 10)
	require.ErrorIs(t, err, routestore.ErrBadPattern)

	n, err := s.Count(t.Context(), &routestore.Filter{Families: v4})
	require.NoError(t, err)
	assert.Equal(t, uint64(4), n.Paths)
}

func TestPagination(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	want := []string{"10.0.0.0/24", "10.0.1.0/24", "10.0.2.0/24", "10.0.3.0/24", "10.0.4.0/24"}
	for _, p := range want {
		f.put(time.Now(), peerA, "ipv4-unicast", "", p, false)
	}
	var got []string
	cur := ""
	for page := 0; ; page++ {
		rs, next, err := s.Routes(t.Context(), &routestore.Filter{}, cur, 2)
		require.NoError(t, err)
		got = append(got, nlris(rs)...)
		if cur = next; cur == "" {
			assert.Equal(t, 2, page)
			break
		}
	}
	assert.Equal(t, want, got)
	for _, bad := range []string{"!!", base64.RawURLEncoding.EncodeToString([]byte("[]")), base64.RawURLEncoding.EncodeToString([]byte(`{"a":"x"}`))} {
		_, _, err := s.Routes(t.Context(), &routestore.Filter{}, bad, 2)
		require.ErrorIs(t, err, routestore.ErrBadCursor)
	}
}

// TestTimeMachine walks one route through its life, with keyframes cut in the
// middle, and checks every moment.
func TestTimeMachine(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	t0 := time.Now().Add(-20 * time.Hour).Truncate(time.Second)
	at := func(h float64) time.Time { return t0.Add(time.Duration(h * float64(time.Hour))) }
	f.put(at(0), peerA, "ipv4-unicast", "", "203.0.113.0/24", false, path("65001 65002", 1, 65001, 65002))
	f.put(at(0), peerA, "ipv4-unicast", "", "198.51.100.0/24", false) // Never changes.
	require.NoError(t, s.Keyframe(t.Context(), at(2), nil))
	f.put(at(4), peerA, "ipv4-unicast", "", "203.0.113.0/24", false, path("65001 65666", 2, 65001, 65666))
	f.put(at(6), peerA, "ipv4-unicast", "", "203.0.113.0/24", true)
	require.NoError(t, s.Keyframe(t.Context(), at(8), nil))
	f.put(at(10), peerA, "ipv4-unicast", "", "203.0.113.0/24", false, path("65001 65002", 1, 65001, 65002))

	flt := routestore.Filter{NLRI: "203.0.113.0/24"}
	for h, want := range map[float64]string{1: "65001 65002", 3: "65001 65002", 5: "65001 65666", 7: "", 9: "", 11: "65001 65002"} {
		flt.At = at(h)
		rs := list(t, s, flt)
		if want == "" {
			assert.Empty(t, rs, "hour %v", h)
			continue
		}
		if assert.Len(t, rs, 1, "hour %v", h) {
			assert.Equal(t, want, rs[0].ASPath, "hour %v", h)
		}
	}
	assert.Empty(t, list(t, s, routestore.Filter{At: at(-1)}), "nothing existed yet")
	// The stable route is only known through keyframes by now, and keeps its age.
	rs := list(t, s, routestore.Filter{NLRI: "198.51.100.0/24", At: at(11)})
	require.Len(t, rs, 1)
	assert.WithinDuration(t, at(0), rs[0].ChangedAt, time.Second)

	// A past route must not be found by an attribute it no longer had.
	bad := uint32(65666)
	assert.Empty(t, list(t, s, routestore.Filter{OriginAS: &bad, At: at(11)}))
	assert.Len(t, list(t, s, routestore.Filter{OriginAS: &bad, At: at(5)}), 1)

	h, err := s.History(t.Context(), &routestore.Filter{NLRI: "203.0.113.0/24"}, at(-1), at(12), 0, 0, 10)
	require.NoError(t, err)
	require.Len(t, h, 4, "keyframes are not changes")
	assert.Equal(t, []string{"announce", "withdraw", "announce", "announce"}, []string{h[0].Kind, h[1].Kind, h[2].Kind, h[3].Kind})
	older, err := s.History(t.Context(), &routestore.Filter{NLRI: "203.0.113.0/24"}, at(-1), at(12), h[1].Seq, 0, 10)
	require.NoError(t, err)
	assert.Len(t, older, 2)
	newer, err := s.History(t.Context(), &routestore.Filter{}, at(-1), at(12), 0, h[1].Seq, 10)
	require.NoError(t, err)
	assert.Len(t, newer, 1)

	d := func(a, b float64, f routestore.Filter) []routestore.Change {
		cs, err := s.Diff(t.Context(), &f, at(a), at(b), nil, nil, 100)
		require.NoError(t, err)
		return cs
	}
	cs := d(3, 5, routestore.Filter{})
	require.Len(t, cs, 1)
	assert.Equal(t, "changed", cs[0].Change)
	assert.Equal(t, "65001 65002", cs[0].OldASPath)
	assert.Equal(t, "65001 65666", cs[0].NewASPath)
	assert.Equal(t, "removed", d(3, 7, routestore.Filter{})[0].Change)
	assert.Equal(t, "added", d(7, 11, routestore.Filter{})[0].Change)
	assert.Len(t, d(-1, 1, routestore.Filter{}), 2)
	assert.Empty(t, d(1, 11, routestore.Filter{}), "changed and changed back")
	assert.Len(t, d(3, 5, routestore.Filter{OriginAS: &bad}), 1)

	last, err := s.LastKeyframe(t.Context())
	require.NoError(t, err)
	assert.WithinDuration(t, at(8), last, time.Second)
}

func TestSweepDedupAndCompact(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	now := time.Now().Add(-time.Minute)
	f.put(now, peerA, "ipv4-unicast", "", "203.0.113.0/24", false)
	f.put(now, peerA, "ipv6-unicast", "", "2001:db8::/32", false)
	next := &pb.Peer{Id: "peer-a", Router: "10.0.0.1", SessionId: 200}
	f.put(now, next, "ipv4-unicast", "", "198.51.100.0/24", false)

	seq := uint64(time.Now().UnixNano())
	for range 2 { // Idempotent.
		require.NoError(t, s.Sweep(t.Context(), []routestore.Sweep{{Collector: "col-1", PeerID: "peer-a", Family: "ipv4-unicast", Before: 200, Seq: seq}}, false))
	}
	assert.Equal(t, []string{"198.51.100.0/24", "2001:db8::/32"}, nlris(list(t, s, routestore.Filter{})))
	require.NoError(t, s.Sweep(t.Context(), []routestore.Sweep{{Collector: "col-1", PeerID: "it's", Before: 9, Seq: 9}, {Collector: "col-1", PeerID: "peer-a", Before: 201, Seq: seq + 1}}, false))
	assert.Empty(t, list(t, s, routestore.Filter{}))
	require.NoError(t, s.Compact(t.Context()))
	assert.Empty(t, list(t, s, routestore.Filter{}))
	h, err := s.History(t.Context(), &routestore.Filter{}, now.Add(-time.Hour), time.Now().Add(time.Hour), 0, 0, 100)
	require.NoError(t, err)
	assert.Len(t, h, 6, "three announcements and one withdrawal each")

	// A redelivered batch is stored once.
	b := &pb.Batch{BootId: 9, Seq: 9, Peers: []*pb.Peer{peerA}, Attributes: []*pb.Attributes{{}},
		Routes: []*pb.Route{{Seq: seq + 5, Family: "ipv4-unicast", Nlri: "192.0.2.0/24"}}}
	require.NoError(t, s.Insert(t.Context(), "col-1", b, nil))
	require.NoError(t, s.Insert(t.Context(), "col-1", b, nil))
	h, err = s.History(t.Context(), &routestore.Filter{NLRI: "192.0.2.0/24"}, now, time.Now().Add(time.Hour), 0, 0, 100)
	require.NoError(t, err)
	assert.Len(t, h, 1)

	require.NoError(t, s.Insert(t.Context(), "col-1", &pb.Batch{}, nil))
	b.Routes[0].Peer = 7
	require.ErrorIs(t, s.Insert(t.Context(), "col-1", b, nil), routestore.ErrInvalidBatch)
	b.Routes[0].Peer, b.Routes[0].Attributes = 0, 7
	require.ErrorIs(t, s.Insert(t.Context(), "col-1", b, nil), routestore.ErrInvalidBatch)
}

func TestAnalytics(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	ctx := t.Context()
	now := time.Now().Add(-2 * time.Minute)
	for i := range 6 {
		f.put(now.Add(time.Duration(i)*time.Second), peerA, "ipv4-unicast", "", "203.0.113.0/24", i%2 == 1)
	}
	f.put(now, peerA, "ipv4-unicast", "", "198.51.100.0/24", false, func(_ *pb.Route, a *pb.Attributes) { a.Communities = []string{"no-export"} })
	f.put(now, peerA, "vpnv4", "65000:1", "10.0.0.0/8", false, rts("65000:100", "65000:101"), func(r *pb.Route, _ *pb.Attributes) { r.Labels = []uint32{77} })
	f.put(now, peerA, "l2vpn-evpn", "65000:1", "[5]:[0]:[8]:[10.0.0.0]", false, func(r *pb.Route, a *pb.Attributes) {
		r.Evpn, r.Labels, a.Encapsulation = &pb.Evpn{RouteType: 5}, []uint32{50001}, "vxlan"
	})

	fam, err := s.Families(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, fam, 3)
	testdb.Sample(t, s, time.Now().Add(-time.Second), nil)
	pc, err := s.PeerCounts(ctx)
	require.NoError(t, err)
	assert.Len(t, pc, 3)

	sf := routestore.SeriesFilter{Family: "ipv4-unicast", Collector: "col-1", PeerID: "peer-a", From: time.Now().Add(-10 * time.Minute), To: time.Now(), Step: time.Minute}
	churn, err := s.Churn(ctx, sf)
	require.NoError(t, err)
	var ann, wd uint64
	for _, p := range churn {
		ann, wd = ann+p.Announces, wd+p.Withdraws
	}
	assert.Equal(t, []uint64{4, 3}, []uint64{ann, wd})
	assert.GreaterOrEqual(t, len(churn), 10, "quiet intervals are present")
	sizes, err := s.Sizes(ctx, sf)
	require.NoError(t, err)
	require.Len(t, sizes, 1)
	assert.Equal(t, uint64(1), sizes[0].Routes)

	for d, want := range map[routestore.Distribution]routestore.Bucket{
		routestore.DistOriginAS: {Key: "65002", Count: 3}, routestore.DistTransitAS: {Key: "65001", Count: 3},
		routestore.DistNextHop: {Key: "192.0.2.1", Count: 3}, routestore.DistCommunity: {Key: "no-export", Count: 1},
		routestore.DistRouteTarget: {Key: "65000:100", Count: 1}, routestore.DistPrefixLength: {Key: "0", Count: 1},
		routestore.DistPathLength: {Key: "2", Count: 3}, routestore.DistEVPNType: {Key: "5", Count: 1}, routestore.DistVNI: {Key: "50001", Count: 1},
	} {
		b, err := s.Distribution(ctx, d, "", "", 5)
		require.NoError(t, err, d)
		require.NotEmpty(t, b, d)
		assert.Equal(t, want, b[0], d)
	}
	b, err := s.Distribution(ctx, routestore.DistPrefixLength, "vpnv4", "", 5)
	require.NoError(t, err)
	assert.Equal(t, []routestore.Bucket{{Key: "8", Count: 1}}, b)
	_, err = s.Distribution(ctx, "nope", "", "", 5)
	require.Error(t, err)

	fl, err := s.Flappers(ctx, now.Add(-time.Second), 3, nil, nil, 10)
	require.NoError(t, err)
	require.Len(t, fl, 1)
	assert.Equal(t, uint64(6), fl[0].Changes)

	tu, err := s.RouteTargets(ctx, 10)
	require.NoError(t, err)
	require.Len(t, tu, 2)
	assert.Equal(t, []string{"65000:1"}, tu[0].RDs)
	m, err := s.Members(ctx, []string{"65000:101"})
	require.NoError(t, err)
	require.Len(t, m, 1)
	assert.Equal(t, []uint32{77}, m[0].Labels)
	assert.Equal(t, []string{"65000:100", "65000:101"}, m[0].RouteTargets)
	m, err = s.Members(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, m)

	cov, err := s.Coverage(ctx)
	require.NoError(t, err)
	assert.Equal(t, uint64(9), cov.Events)
}

func TestOpenErrors(t *testing.T) {
	_, err := routestore.Open(context.Background(), "::bad")
	require.Error(t, err)
	_, err = routestore.Open(context.Background(), "clickhouse://u:hunter2@127.0.0.1:1/x")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "hunter2")
	s := testdb.Routes(t)
	require.Error(t, s.Migrate(context.Background(), routestore.Retention{}))
	require.NoError(t, s.Migrate(context.Background(), routestore.Retention{Days: 30, DailySnapshots: 7, StatsDays: 60}), "migrations can run again")
	require.NoError(t, s.Ping(context.Background()))
}

func TestSchemaFilesRunOnce(t *testing.T) {
	s, ctx := testdb.Routes(t), t.Context()
	files := fstest.MapFS{
		"schema/columns.inc":  {Data: []byte("n UInt8")},
		"schema/9001_one.sql": {Data: []byte("CREATE TABLE IF NOT EXISTS once ({{columns}}) ENGINE = Memory;\n-- a comment\nINSERT INTO once VALUES (1);")},
	}
	count := func() (n uint64) {
		t.Helper()
		require.NoError(t, s.Conn().QueryRow(ctx, "SELECT count() FROM once").Scan(&n))
		return n
	}
	require.NoError(t, s.Apply(ctx, files))
	require.NoError(t, s.Apply(ctx, files))
	assert.EqualValues(t, 1, count(), "a file that was applied does not run again")
	files["schema/9002_two.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO once VALUES (2); SELECT broken;")}
	require.ErrorContains(t, s.Apply(ctx, files), "9002_two.sql")
	files["schema/9002_two.sql"].Data = []byte("INSERT INTO once VALUES (2)")
	require.NoError(t, s.Apply(ctx, files), "one that failed runs again")
	assert.EqualValues(t, 3, count())
	require.Error(t, s.Apply(ctx, fstest.MapFS{}))
}

func TestRetention(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	ctx := t.Context()
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	day := func(n int) time.Time { return noon.Add(-time.Duration(n) * 24 * time.Hour) }
	const days = 25
	for n := days; n >= 1; n-- {
		f.put(day(n), peerA, "ipv4-unicast", "", "10.0.0.0/8", false, path("65001", 0, uint32(65000+n)))
		require.NoError(t, s.Keyframe(ctx, day(n).Add(time.Hour), nil))
	}
	count := func() int {
		n := 0
		for d := days; d >= 1; d-- { // The state each evening rests on whichever snapshot is left.
			rs := list(t, s, routestore.Filter{At: day(d).Add(2 * time.Hour)})
			if len(rs) == 1 && rs[0].OriginAS == uint32(65000+d) {
				n++
			}
		}
		return n
	}
	require.Equal(t, days, count())
	full, err := s.Coverage(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, days, full.Events)
	assert.WithinDuration(t, day(days), full.Oldest, time.Second)

	keep := routestore.Retention{Days: 30, DailySnapshots: 7, StatsDays: 30}
	cut, err := s.Thin(ctx, time.Now(), keep)
	require.NoError(t, err)
	assert.True(t, cut.IsZero())
	assert.Equal(t, days, count(), "thinned snapshots lose nothing")
	thin, err := s.Coverage(ctx)
	require.NoError(t, err)
	assert.Less(t, thin.Bytes, full.Bytes)

	keep.MaxBytes = 1 // Nothing fits, so only the newest snapshots stay.
	cut, err = s.Thin(ctx, time.Now(), keep)
	require.NoError(t, err)
	assert.False(t, cut.IsZero())
	assert.Equal(t, uint32(65001), list(t, s, routestore.Filter{At: day(1).Add(2 * time.Hour)})[0].OriginAS)
	left, err := s.Coverage(ctx)
	require.NoError(t, err)
	assert.Less(t, left.Events, uint64(5))
}

func TestFleetQueries(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-10 * time.Minute).Truncate(10 * time.Second)
	for i := range 6 {
		n := string(rune('0' + i))
		p := &pb.Peer{Id: "p" + n, Source: "bgp", Router: "10.0.0." + n, RouterName: "pe" + n, Address: "10.0.0." + n, Rib: "adj-in-pre", SessionId: 1}
		f.put(at, p, "ipv4-unicast", "", "10.0.0.0/8", false)
		f.put(at, p, "ipv4-unicast", "", "10.1.0.0/16", false)
		f.put(at.Add(time.Minute), p, "ipv4-unicast", "", "10.1.0.0/16", i%2 == 1, path("65009", 0, 65009))
	}
	ds, next, err := s.Destinations(t.Context(), &routestore.Filter{}, "", 1)
	require.NoError(t, err)
	require.Len(t, ds, 1)
	assert.Equal(t, "10.0.0.0/8", ds[0].NLRI)
	assert.EqualValues(t, 6, ds[0].Routers)
	assert.Equal(t, []uint32{65002}, ds[0].OriginASNs)
	ds, next, err = s.Destinations(t.Context(), &routestore.Filter{}, next, 1)
	require.NoError(t, err)
	assert.Equal(t, "10.1.0.0/16", ds[0].NLRI)
	assert.EqualValues(t, 3, ds[0].Routers)
	assert.Empty(t, next)
	ds, _, err = s.Destinations(t.Context(), &routestore.Filter{Prefix: netip.MustParsePrefix("10.1.2.3/32"), Match: routestore.MatchLongest}, "", 5)
	require.NoError(t, err)
	require.Len(t, ds, 1)
	assert.Equal(t, "10.1.0.0/16", ds[0].NLRI)
	_, _, err = s.Destinations(t.Context(), &routestore.Filter{}, "?", 5)
	require.ErrorIs(t, err, routestore.ErrBadCursor)

	flt := &routestore.Filter{NLRI: "10.1.0.0/16"}
	ms, err := s.Moments(t.Context(), flt, at.Add(-time.Minute), at.Add(5*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, ms, 3, "eighteen changes are three things that happened")
	kinds := map[string]uint64{}
	for _, m := range ms {
		kinds[m.Kind+" "+m.ASPath] = m.Routers
	}
	assert.Equal(t, map[string]uint64{"withdraw ": 3, "announce 65009": 3, "announce 65001 65002": 6}, kinds)
	marks, err := s.Marks(t.Context(), flt, at.Add(-time.Minute), at.Add(5*time.Minute), 6)
	require.NoError(t, err)
	require.Len(t, marks, 2)
	assert.EqualValues(t, 6, marks[0].Routers)
}

func TestDestinationsKnowTheirTables(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-time.Minute)
	hop := func(h string) routeOpt {
		return func(_ *pb.Route, a *pb.Attributes) { a.NextHop, a.Hash = h, uint64(len(h))+uint64(h[len(h)-1]) }
	}
	monitored := &pb.Peer{Id: "vrf", Source: "bmp", Router: "10.0.0.2", RouterName: "pe2", Address: "10.0.0.3", Rib: "loc-rib", SessionId: 1, Distinguisher: "65000:9"}
	for i := range 4 {
		n := string(rune('1' + i))
		p := &pb.Peer{Id: "p" + n, Source: "bgp", Router: "10.0.1." + n, RouterName: "r" + n, Address: "10.0.1." + n, Rib: "adj-in-pre", SessionId: 1}
		f.put(at, p, "ipv4-unicast", "", "20.0.0.0/8", false, hop("192.0.2."+n))
	}
	f.put(at, monitored, "ipv4-unicast", "", "20.0.0.0/8", false)
	f.put(at, monitored, "ipv4-unicast", "", "21.0.0.0/8", false)
	many := make([]string, 12)
	for i := range many {
		many[i] = fmt.Sprintf("65000:1%02d", i)
	}
	f.put(at, peerA, "vpnv4", "65000:1", "22.0.0.0/8", false, rts(many...))
	ds, _, err := s.Destinations(t.Context(), &routestore.Filter{}, "", 10)
	require.NoError(t, err)
	got := map[string]routestore.DestinationSummary{}
	for _, d := range ds {
		got[d.NLRI] = d
	}
	both := got["20.0.0.0/8"]
	assert.True(t, both.Global)
	assert.Equal(t, []string{"65000:9"}, both.PeerRDs)
	assert.Len(t, both.NextHopList, 3)
	assert.EqualValues(t, 4, both.NextHops, "the number stays whole")
	assert.False(t, got["21.0.0.0/8"].Global, "a VRF that a router reports is not the global table")
	vpn := got["22.0.0.0/8"]
	assert.False(t, vpn.Global)
	assert.Empty(t, vpn.PeerRDs)
	assert.NotNil(t, vpn.PeerRDs)
	assert.Len(t, vpn.RTs, 10)
	assert.Equal(t, many, vpn.Targets, "a VRF may import any of them")
}

// The paths in use, as a list can count them: what a router decided goes before
// what it advertises, and what it only received is not in use.
func TestDestinationsCountThePathsInUse(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-time.Minute)
	from := func(id, router, source, rib string) *pb.Peer {
		return &pb.Peer{Id: id, Source: source, Router: router, RouterName: router, Address: "10.0.9.1", Rib: rib, SessionId: 1}
	}
	with := func(hash uint64, pref uint32, hop string) routeOpt {
		return func(_ *pb.Route, a *pb.Attributes) { a.Hash, a.LocalPref, a.NextHop = hash, &pref, hop }
	}
	put := func(p *pb.Peer, nlri string, o routeOpt) { f.put(at, p, "ipv4-unicast", "", nlri, false, o) }
	put(from("a", "r1", "bgp", "adj-in-pre"), "20.0.0.0/8", with(1, 200, "192.0.2.1"))
	put(from("b", "r2", "bgp", "adj-in-pre"), "20.0.0.0/8", with(2, 200, "192.0.2.2")) // The same path over another exit.
	put(from("c", "r3", "bmp", "loc-rib"), "20.0.0.0/8", with(3, 100, "192.0.2.3"))
	put(from("d", "r3", "bgp", "adj-in-pre"), "20.0.0.0/8", with(4, 50, "192.0.2.3"))
	put(from("e", "r3", "bmp", "adj-in-pre"), "20.0.0.0/8", with(5, 10, "192.0.2.3"))
	put(from("e", "r3", "bmp", "adj-in-pre"), "21.0.0.0/8", with(5, 10, "192.0.2.3"))
	// With ADD-PATH a router offers paths, and does not say which it uses.
	for i := range uint64(2) {
		put(from("f", "r4", "bgp", "adj-in-pre"), "22.0.0.0/8", func(r *pb.Route, a *pb.Attributes) {
			r.PathId = uint32(i + 1)
			with(6+i, uint32(100+i), "192.0.2.4")(r, a)
		})
	}
	for _, when := range []time.Time{{}, time.Now()} {
		ds, _, err := s.Destinations(t.Context(), &routestore.Filter{At: when}, "", 10)
		require.NoError(t, err)
		require.Len(t, ds, 3)
		assert.EqualValues(t, 2, ds[2].Paths)
		assert.EqualValues(t, 0, ds[2].UsedPaths, "offered, not in use")
		assert.EqualValues(t, 2, ds[0].UsedPaths, "one with preference 200, one with 100")
		assert.EqualValues(t, 3, ds[0].Routers)
		assert.EqualValues(t, 0, ds[1].UsedPaths, "nobody says that it is in use")
	}
}

func TestSessionResetsAreNotFlapping(t *testing.T) {
	s := testdb.Routes(t)
	ctx, at := t.Context(), time.Now().Add(-time.Minute)
	for i := range uint64(6) {
		f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p", RouterName: "pe1", SessionId: i + 1}}
		when := at.Add(time.Duration(i) * time.Second)
		f.Announce(when, "ipv4-unicast", "", "10.0.0.0/24")
		require.NoError(t, s.Sweep(ctx, []routestore.Sweep{{Collector: "col-1", PeerID: "p", Before: i + 2, Seq: uint64(when.Add(time.Second / 2).UnixNano())}}, false))
	}
	fl, err := s.Flappers(ctx, at.Add(-time.Minute), 3, nil, nil, 10)
	require.NoError(t, err)
	assert.Empty(t, fl, "the session flaps, not the route")
}

// Routers can send updates all day that change no path. Those that do have to be told apart.
func TestWhatKeepsChanging(t *testing.T) {
	s := testdb.Routes(t)
	at := time.Now().Add(-time.Minute)
	f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p", RouterName: "pe1", SessionId: 1}}
	for i := range uint32(8) {
		when := at.Add(time.Duration(i) * time.Second)
		f.Announce(when, "ipv4-unicast", "", "10.1.0.0/24", testdb.Path("1 2", 1, 2), func(_ *pb.Route, a *pb.Attributes) {
			a.Communities = []string{fmt.Sprintf("65000:%d", i)}
			a.Med = new(i / 4)
		})
		f.Announce(when, "ipv4-unicast", "", "10.2.0.0/24", testdb.Path(fmt.Sprintf("1 %d 2", i+5), 1, i+5, 2), func(_ *pb.Route, a *pb.Attributes) {
			a.Communities = []string{fmt.Sprintf("65000:%d", i)}
		})
		f.Announce(when, "ipv4-unicast", "", "10.4.0.0/24", testdb.Path("1 2", 1, 2), func(r *pb.Route, a *pb.Attributes) {
			odd := i%2 == 1
			a.Origin = map[bool]string{false: "igp", true: "incomplete"}[odd]
			a.AtomicAggregate, r.Labels = odd, []uint32{i}
			a.OriginatorId = fmt.Sprintf("10.0.0.%d", i)
			a.ClusterList, a.Other = []string{a.OriginatorId}, []string{a.OriginatorId}
		})
		if i%2 == 0 {
			f.Announce(when, "ipv4-unicast", "", "10.3.0.0/24", testdb.Path("1 2", 1, 2))
		} else {
			f.Withdraw(when, "ipv4-unicast", "", "10.3.0.0/24")
		}
	}
	fl, err := s.Flappers(t.Context(), at.Add(-time.Minute), 3, nil, nil, 10)
	require.NoError(t, err)
	require.Len(t, fl, 4)
	got := map[string]routestore.Flapper{}
	for _, x := range fl {
		got[x.NLRI] = x
	}
	assert.EqualValues(t, 7, got["10.1.0.0/24"].SamePath, "the first one is not known to have changed nothing")
	assert.Equal(t, []string{"communities", "MED"}, got["10.1.0.0/24"].Attributes)
	assert.Equal(t, []string{"origin", "aggregator", "originator", "cluster list", "labels", "other attributes"}, got["10.4.0.0/24"].Attributes)
	assert.Zero(t, got["10.2.0.0/24"].SamePath, "communities that come with a new path are not noise")
	assert.Zero(t, got["10.3.0.0/24"].SamePath)
	assert.Empty(t, got["10.3.0.0/24"].Attributes)
}

// Every attribute that can be asked for has to be a valid condition.
func TestPresenceConditions(t *testing.T) {
	s := testdb.Routes(t)
	for name := range routestore.Presence {
		_, _, err := s.Routes(t.Context(), &routestore.Filter{Present: []string{name}}, "", 1)
		require.NoError(t, err, name)
	}
	for name := range routestore.NumberColumns {
		_, _, err := s.Routes(t.Context(), &routestore.Filter{Numbers: []routestore.Comparison{{Column: name, Op: ">", Value: 1}}}, "", 1)
		require.NoError(t, err, name)
	}
	for name := range routestore.TextColumns {
		_, _, err := s.Routes(t.Context(), &routestore.Filter{Texts: map[string]string{name: "10.0.0.1"}}, "", 1)
		require.NoError(t, err, name)
	}
}

// A measurement can arrive while the detectors work on an earlier moment. It
// must not make every table look empty.
func TestSizeChangesIgnoreLaterMeasurements(t *testing.T) {
	s := testdb.Routes(t)
	now := time.Now().Truncate(time.Second)
	f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p1", RouterName: "rr1", SessionId: 1}}
	for i := range 5 {
		f.Announce(now.Add(-time.Hour), "ipv4-unicast", "", fmt.Sprintf("20.%d.0.0/16", i))
	}
	for _, at := range []time.Duration{-2 * time.Minute, -time.Minute, 5 * time.Second} {
		testdb.Sample(t, s, now.Add(at), nil)
	}
	cs, err := s.SizeChanges(t.Context(), now, 10*time.Minute, 3)
	require.NoError(t, err)
	assert.Empty(t, cs)
}

// A collector was cut off when the snapshot was taken, and then delivered what
// had happened hours before it.
func TestNewsFromBeforeTheKeyframe(t *testing.T) {
	s := testdb.Routes(t)
	now := time.Now()
	f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p", RouterName: "pe1", SessionId: 1}}
	f.Announce(now.Add(-9*time.Hour), "ipv4-unicast", "", "10.1.0.0/16")
	f.Announce(now.Add(-9*time.Hour), "ipv4-unicast", "", "10.3.0.0/16")
	require.NoError(t, s.Keyframe(t.Context(), now, nil))
	f.Withdraw(now.Add(-3*time.Hour), "ipv4-unicast", "", "10.1.0.0/16")
	f.Announce(now.Add(-3*time.Hour), "ipv4-unicast", "", "10.2.0.0/16")
	want := []string{"10.2.0.0/16", "10.3.0.0/16"}
	assert.Equal(t, want, nlris(list(t, s, routestore.Filter{})))
	assert.Equal(t, want, nlris(list(t, s, routestore.Filter{At: time.Now()})))
}

// Cleaning up withdraws everything at the same moment. Whoever follows the
// changes in pages must see all of them.
func TestFollowALostSession(t *testing.T) {
	s := testdb.Routes(t)
	start := time.Now()
	f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p", RouterName: "pe1", SessionId: 1}}
	for i := range 25 {
		f.Announce(start, "ipv4-unicast", "", fmt.Sprintf("10.%d.0.0/16", i))
	}
	require.NoError(t, s.Sweep(t.Context(), []routestore.Sweep{{Collector: "col-1", PeerID: "p", Before: 2, Seq: uint64(time.Now().UnixNano()), Gone: true}}, false))
	seen := map[string]bool{}
	pos := routestore.Position{At: start.Add(-time.Minute)}
	for range 20 {
		rs, next, _, err := s.Follow(t.Context(), &routestore.Filter{}, "", pos, time.Now().Add(time.Minute), 10)
		require.NoError(t, err)
		for i := range rs {
			if rs[i].Kind == "withdraw" {
				seen[rs[i].NLRI] = true
			}
		}
		pos = next
	}
	assert.Len(t, seen, 25)
}

func TestARepeatedBatchCountsOnce(t *testing.T) {
	s := testdb.Routes(t)
	at := time.Now().Add(-time.Minute)
	b := &pb.Batch{BootId: 3, Seq: 1, Peers: []*pb.Peer{peerA}, Attributes: []*pb.Attributes{{}},
		Routes: []*pb.Route{{Seq: uint64(at.UnixNano()), Family: "ipv4-unicast", Nlri: "192.0.2.0/24"}}}
	for range 3 {
		require.NoError(t, s.Insert(t.Context(), "col-1", b, nil))
	}
	cs, err := s.Churn(t.Context(), routestore.SeriesFilter{From: at.Add(-time.Hour), To: time.Now(), Step: time.Hour})
	require.NoError(t, err)
	var n uint64
	for _, c := range cs {
		n += c.Announces
	}
	assert.EqualValues(t, 1, n)
}

// A network with every session on two collectors has as many views on standby
// as it has sessions.
func TestTensOfThousandsOfViewsOnStandby(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	other := &pb.Peer{Id: "it's\tpeer\\b", Source: "bgp", Router: "10.0.0.2", RouterName: "rr2", Address: "10.0.0.2", Asn: 65000, SessionId: 100}
	now := time.Now().Add(-time.Minute)
	f.put(now, peerA, "ipv4-unicast", "", "10.0.0.0/24", false)
	f.put(now, other, "ipv4-unicast", "", "10.0.1.0/24", false)
	standby := []routestore.View{{Collector: "col-1", PeerID: other.Id}}
	for i := range 100_000 {
		standby = append(standby, routestore.View{Collector: fmt.Sprintf("collector-%d", i%250), PeerID: fmt.Sprintf("%016x", i)})
	}
	rs, _, err := s.Routes(t.Context(), &routestore.Filter{Skip: standby}, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.0/24"}, nlris(rs))
	require.NoError(t, s.Keyframe(t.Context(), time.Now(), standby))
	testdb.Sample(t, s, time.Now(), standby)
}

// Some routers have the internet in a VRF, and an own AS number in front of
// every path.
func TestNeighborsInVRF(t *testing.T) {
	ctx, dsn := t.Context(), testdb.RoutesDSN(t)
	s, err := routestore.Open(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Migrate(ctx, routestore.Retention{Days: 30, DailySnapshots: 7, StatsDays: 60}))
	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	at := time.Now().Add(-time.Minute)
	table := func(id, router, rd string, size int, paths map[string][]uint32) {
		f := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: id, Source: "bmp", Router: "10.0.0.1", RouterName: router, Asn: 65000, Rib: "loc-rib", Distinguisher: rd, SessionId: 1}}
		for p, as := range paths {
			f.Announce(at, "ipv4-unicast", "", p, testdb.Path(strings.Trim(fmt.Sprint(as), "[]"), as...))
		}
		require.NoError(t, conn.Exec(ctx, fmt.Sprintf("INSERT INTO rib_counts VALUES (now(), 'col-1', '%s', 'ipv4-unicast', %d, 0)", id, size)))
	}
	table("a", "r1", "0:5", 1_100_000, map[string][]uint32{"20.1.0.0/16": {64500, 64500, 64501, 174}, "20.2.0.0/16": {64500, 64501, 174, 9}, "20.3.0.0/16": {64500}})
	table("b", "r1", "0:7", 30, map[string][]uint32{"30.1.0.0/16": {64512}})    // A customer.
	table("c", "r2", "0:5", 30, map[string][]uint32{"30.2.0.0/16": {64513, 5}}) // The same number means another VRF there.
	own := []routestore.ASNs{{First: 64500, Last: 64500}}
	ns, err := s.NeighborUses(ctx, "ipv4-unicast", own)
	require.NoError(t, err)
	assert.Equal(t, []routestore.NeighborUse{{ASN: 64501, Destinations: 2, Only: 2, Paths: 2, Routers: 1, PathLength: 2.5}}, ns)
	far, err := s.Beyond(ctx, own, 10)
	require.NoError(t, err)
	assert.Equal(t, []routestore.Reached{{ASN: 174, Destinations: 2, Originated: 1}, {ASN: 9, Destinations: 1, Originated: 1}}, far)
}
