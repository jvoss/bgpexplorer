package detect_test

import (
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bogons"
	"github.com/jvoss/bgpexplorer/internal/detect"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var (
	quiet = slog.New(slog.NewTextHandler(io.Discard, nil))
	rr    = &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1", Asn: 65000, Rib: "adj-in-pre", SessionId: 1}
)

type lab struct {
	*testdb.Feed
	t     *testing.T
	meta  *metastore.Store
	rpki  *rpki.Validator
	space bogons.Set
	cfg   detect.Config
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{t: t, Feed: &testdb.Feed{T: t, Store: testdb.Routes(t), Peer: rr}, meta: testdb.Meta(t), rpki: &rpki.Validator{}, cfg: detect.DefaultConfig()}
	require.NoError(t, l.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, l.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", Families: []string{}, Since: time.Now().Add(-48 * time.Hour), SessionID: 1}))
	return l
}

// soon is when what was stored just now has settled.
func soon() time.Time { return time.Now().Add(10 * time.Second) }

func (l *lab) run() map[string][]metastore.Anomaly {
	l.t.Helper()
	require.NoError(l.t, detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet).Run(l.t.Context(), soon()))
	as, err := l.meta.Anomalies(l.t.Context(), metastore.AnomalyFilter{Limit: 100})
	require.NoError(l.t, err)
	out := map[string][]metastore.Anomaly{}
	for _, a := range as {
		out[a.Kind] = append(out[a.Kind], a)
	}
	return out
}

const v4 = "ipv4-unicast"

func TestQuietNetwork(t *testing.T) {
	l := newLab(t)
	// A first full table is not news, even with specifics inside aggregates.
	now := time.Now().Add(-time.Minute)
	l.Announce(now, v4, "", "11.0.0.0/8", testdb.Path("3356 100", 3356, 100))
	l.Announce(now, v4, "", "11.1.0.0/16", testdb.Path("3356 200", 3356, 200))
	assert.Empty(t, l.run())
}

func TestHijacks(t *testing.T) {
	l := newLab(t)
	require.NoError(t, l.rpki.Load(strings.NewReader(`{"roas":[{"asn":100,"prefix":"11.0.0.0/8","maxLength":8},{"asn":300,"prefix":"12.0.0.0/16","maxLength":16}]}`)))
	old, now := time.Now().Add(-5*time.Hour), time.Now().Add(-time.Minute)
	l.Announce(old, v4, "", "11.0.0.0/8", testdb.Path("3356 100", 3356, 100))
	l.Announce(old, v4, "", "12.0.0.0/16", testdb.Path("3356 100", 3356, 100))
	l.Announce(old, v4, "", "13.0.0.0/16", testdb.Path("3356 100", 3356, 100))
	l.Announce(old, "ipv6-unicast", "", "2600::/28", testdb.Path("3356 100", 3356, 100))
	l.Announce(now, v4, "", "11.0.0.0/8", testdb.Path("3356 666", 3356, 666))
	l.Announce(now, v4, "", "12.0.0.0/16", testdb.Path("3356 300", 3356, 300))
	l.Announce(now, v4, "", "13.0.0.0/16", testdb.Path("1299 100", 1299, 100))          // Same origin, new path.
	l.Announce(now, v4, "", "13.0.1.0/24", testdb.Path("3356 666", 3356, 666))          // Stolen specific.
	l.Announce(now, v4, "", "13.0.2.0/24", testdb.Path("3356 100 700", 3356, 100, 700)) // Customer of the holder.
	l.Announce(now, "ipv6-unicast", "", "2600:0:1::/48", testdb.Path("3356 666", 3356, 666))
	got := l.run()
	require.Len(t, got[detect.KindOriginChange], 2)
	sev := map[string]string{}
	for _, a := range got[detect.KindOriginChange] {
		sev[a.NLRI] = a.Severity
	}
	assert.Equal(t, map[string]string{"11.0.0.0/8": "critical", "12.0.0.0/16": "info"}, sev, "a ROA settles severity")
	require.Len(t, got[detect.KindSubPrefix], 2)
	assert.ElementsMatch(t, []string{"13.0.1.0/24", "2600:0:1::/48"}, []string{got[detect.KindSubPrefix][0].NLRI, got[detect.KindSubPrefix][1].NLRI})
	invalid := map[string]string{}
	for _, a := range got[detect.KindRPKIInvalid] {
		invalid[a.Title] = string(a.Details)
	}
	require.Len(t, invalid, 2, "AS100 had 12.0.0.0/16 before AS300 took it over")
	assert.Contains(t, invalid["AS666 announces a prefix that RPKI forbids"], "rr1")

	assert.Len(t, l.run()[detect.KindOriginChange], 2, "a second pass reports nothing twice")
}

// A collector keeps changes while the server is away. They count all the same.
func TestLateNews(t *testing.T) {
	l := newLab(t)
	d := detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	long := time.Now().Add(-5 * time.Hour)
	l.Announce(long, v4, "", "11.0.0.0/8", testdb.Path("3356 100", 3356, 100))
	require.NoError(t, d.Run(t.Context(), soon()))
	time.Sleep(6 * time.Second) // The first window ends 5 s from its start.
	l.Announce(time.Now().Add(-time.Hour), v4, "", "11.0.0.0/8", testdb.Path("3356 666", 3356, 666))
	l.Announce(time.Now().Add(-time.Hour), v4, "", "11.5.0.0/16", testdb.Path("3356 666", 3356, 666))
	require.NoError(t, d.Run(t.Context(), soon()))
	as, err := l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Limit: 9})
	require.NoError(t, err)
	kinds := []string{}
	for _, a := range as {
		kinds = append(kinds, a.Kind)
	}
	assert.ElementsMatch(t, []string{detect.KindOriginChange, detect.KindSubPrefix}, kinds)
}

// What a check could not look for is not over.
func TestNoFalseAllClear(t *testing.T) {
	l := newLab(t)
	d := detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	for _, k := range []string{detect.KindCustomerLeak, detect.KindOwnInvalid, detect.KindSessionFlap} {
		_, err := l.meta.RecordAnomalies(t.Context(), []metastore.Anomaly{{Fingerprint: k, Kind: k, Severity: "critical", Title: k, LastSeen: time.Now().Add(-time.Hour)}})
		require.NoError(t, err)
	}
	require.NoError(t, l.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "RED", Export: []string{"65000:1"}, Import: []string{}}}))
	require.NoError(t, l.Store.Close())
	require.Error(t, d.Run(t.Context(), time.Now()))
	as, err := l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Limit: 9})
	require.NoError(t, err)
	kinds := []string{}
	for _, a := range as {
		kinds = append(kinds, a.Kind)
	}
	assert.ElementsMatch(t, []string{detect.KindCustomerLeak, detect.KindOwnInvalid}, kinds, "only the check of the sessions ran")
}

func TestNeighborsHaveNames(t *testing.T) {
	l := newLab(t)
	p := &metastore.Peer{Collector: "col-1", ID: "n1", Source: "bmp", RIB: "adj-in-pre", Router: "10.0.0.2", RouterName: "edge1", Address: "203.0.113.1", ASN: 3356, Families: []string{}, Since: time.Now().Add(-time.Hour), SessionID: 1}
	require.NoError(t, l.meta.PeerUp(t.Context(), p))
	require.NoError(t, l.meta.PeerDown(t.Context(), p, time.Now(), "hold timer"))
	got := l.run()[detect.KindSessionDown]
	require.Len(t, got, 1)
	assert.Equal(t, "Session of edge1 with AS3356 (203.0.113.1) is down", got[0].Title)
	assert.Equal(t, "warning", got[0].Severity)
}

func TestLeaksHygieneAndDefault(t *testing.T) {
	l := newLab(t)
	now := time.Now().Add(-time.Minute)
	l.Announce(now, v4, "", "20.0.0.0/16", testdb.Path("3356 9999 1299 5", 3356, 9999, 1299, 5))
	l.Announce(now, v4, "", "20.1.0.0/16", testdb.Path("3356 1299 5", 3356, 1299, 5))
	l.Announce(now, v4, "", "20.2.0.0/16", testdb.Path("3356 3356 1299 5", 3356, 3356, 1299, 5))
	l.Announce(now, v4, "", "10.1.0.0/16", testdb.Path("3356 5", 3356, 5))
	l.Announce(now, v4, "", "20.3.0.0/25", testdb.Path("3356 64512 5", 3356, 64512, 5))
	l.Announce(now, v4, "", "10.2.0.0/16", testdb.Path("")) // Our own network may use private space.
	l.Announce(now, v4, "", "0.0.0.0/0")
	l.Withdraw(now, v4, "", "0.0.0.0/0")
	// A router that hears a default from two neighbors still has one.
	for i, id := range []string{"n1", "n2"} {
		f := &testdb.Feed{T: t, Store: l.Store, Peer: &pb.Peer{Id: id, Source: "bmp", Router: "10.0.0.2", RouterName: "edge1", Address: "203.0.113." + strconv.Itoa(i+1), Asn: 3356, Rib: "adj-in-pre", SessionId: 1}}
		f.Announce(now, v4, "", "0.0.0.0/0")
		if i == 0 {
			f.Withdraw(now, v4, "", "0.0.0.0/0")
		}
	}
	got := l.run()
	require.Len(t, got[detect.KindRouteLeak], 1)
	assert.Contains(t, got[detect.KindRouteLeak][0].Title, "AS9999")
	rules := map[string]string{}
	for _, a := range got[detect.KindHygiene] {
		rules[a.Title] = string(a.Details)
	}
	assert.Len(t, rules, 3)
	assert.Contains(t, rules["rr1 announces reserved address space"], "10.1.0.0/16")
	assert.NotContains(t, rules["rr1 announces reserved address space"], "10.2.0.0/16")
	require.Len(t, got[detect.KindDefaultLost], 1)
	assert.Equal(t, "rr1 has lost its default route", got[detect.KindDefaultLost][0].Title)
}

func TestEVPN(t *testing.T) {
	l := newLab(t)
	now := time.Now().Add(-time.Minute)
	const mac = "00:50:56:00:00:01"
	for i := range uint32(7) {
		l.Announce(now.Add(time.Duration(i)*time.Second), "l2vpn-evpn", fmt.Sprintf("10.0.0.%d:1", i%2), "[2]:[0]:[48]:["+mac+"]:[32]:[10.1.1.1]",
			testdb.MACIP(mac, "10.1.1.1", i), testdb.Targets("65000:10"), testdb.NextHop(fmt.Sprintf("10.0.0.%d", i%2)))
	}
	l.Announce(now, "l2vpn-evpn", "10.0.0.3:1", "[2]:[0]:[48]:[00:50:56:00:00:02]:[32]:[10.1.1.1]",
		testdb.MACIP("00:50:56:00:00:02", "10.1.1.1", 0), testdb.Targets("65000:10"))
	got := l.run()
	require.Len(t, got[detect.KindMACFlap], 1)
	assert.Contains(t, got[detect.KindMACFlap][0].Title, "moved 6 times between 2 VTEPs")
	require.Len(t, got[detect.KindDuplicateIP], 1)
	assert.Equal(t, "10.1.1.1 is claimed by 2 MAC addresses", got[detect.KindDuplicateIP][0].Title)
}

func TestCatalog(t *testing.T) {
	l := newLab(t)
	now := time.Now().Add(-time.Minute)
	require.NoError(t, l.meta.ImportVRFs(t.Context(), []metastore.VRF{
		{Name: "RED", Customer: "Acme", Export: []string{"65000:1"}, Import: []string{"65000:1"}},
		{Name: "BLUE", Customer: "Globex", Export: []string{"65000:2"}, Import: []string{"65000:2"}},
		{Name: "RED-HUB", Customer: "Acme", Export: []string{"65000:3"}},
	}))
	l.Announce(now, "vpnv4", "65000:1", "10.0.0.0/24", testdb.Targets("65000:1", "65000:2"))
	l.Announce(now, "vpnv4", "65000:3", "10.0.0.0/24", testdb.Targets("65000:1", "65000:3"))
	l.Announce(now, "vpnv4", "65000:4", "10.0.0.0/24", testdb.Targets("65000:99"))
	got := l.run()
	require.Len(t, got[detect.KindCustomerLeak], 1)
	assert.Equal(t, "RD 65000:1 exports into VRFs of Acme and Globex", got[detect.KindCustomerLeak][0].Title)
	require.Len(t, got[detect.KindUnknownTarget], 1)
	assert.Contains(t, got[detect.KindUnknownTarget][0].Title, "65000:99")
}

func TestVolumeAndSessions(t *testing.T) {
	l := newLab(t)
	l.cfg.MinRoutes, l.cfg.StormPerMinute, l.cfg.FlapChanges = 2, 2, 5
	l.cfg.CollectorGrace = 0
	ctx := t.Context()
	now := time.Now()
	l.Announce(now.Add(-3*time.Hour), v4, "", "20.0.0.0/16", testdb.Path("3356 5", 3356, 5))
	for i := range 4 {
		l.Announce(now.Add(-9*time.Minute), v4, "", fmt.Sprintf("20.%d.0.0/16", i+1), testdb.Path("3356 5", 3356, 5))
	}
	testdb.Sample(t, l.Store, now.Add(-8*time.Minute), nil)
	for i := range 6 {
		at := now.Add(-2*time.Minute + time.Duration(i)*time.Second)
		if i%2 == 0 {
			l.Withdraw(at, v4, "", "20.0.0.0/16")
		} else {
			l.Announce(at, v4, "", "20.0.0.0/16", testdb.Path("3356 5", 3356, 5))
		}
	}
	for i := range 4 {
		l.Withdraw(now.Add(-2*time.Minute), v4, "", fmt.Sprintf("20.%d.0.0/16", i+1))
	}
	testdb.Sample(t, l.Store, now.Add(-30*time.Second), nil)

	p := &metastore.Peer{Collector: "col-1", ID: "p2", RouterName: "pe9", Families: []string{}}
	for i := range int64(3) {
		p.SessionID, p.Since = i+1, now.Add(-time.Duration(10-i)*time.Minute)
		require.NoError(t, l.meta.PeerUp(ctx, p))
		require.NoError(t, l.meta.PeerDown(ctx, p, p.Since.Add(time.Second), "hold timer"))
	}
	require.NoError(t, l.meta.CollectorOffline(ctx, "col-1", ""))
	got := l.run()
	require.Len(t, got[detect.KindMassWithdrawal], 1)
	assert.Contains(t, got[detect.KindMassWithdrawal][0].Title, "fell from 5 to 1")
	assert.Len(t, got[detect.KindStorm], 1)
	require.Len(t, got[detect.KindFlapping], 1)
	assert.Equal(t, "20.0.0.0/16", got[detect.KindFlapping][0].NLRI)
	require.Len(t, got[detect.KindSessionDown], 1)
	assert.Contains(t, got[detect.KindSessionDown][0].Title, "pe9")
	assert.Len(t, got[detect.KindSessionFlap], 1)
	assert.Len(t, got[detect.KindCollectorDown], 1)
}

func TestUpdatesThatChangeNoPath(t *testing.T) {
	l := newLab(t)
	l.cfg.FlapChanges = 5
	now := time.Now()
	for i := range 12 {
		at := now.Add(-2*time.Minute + time.Duration(i)*time.Second)
		l.Announce(at, v4, "", "20.0.0.0/16", testdb.Path("3356 5", 3356, 5), func(_ *pb.Route, a *pb.Attributes) { a.Communities = []string{fmt.Sprintf("3356:%d", i)} })
		// One whose path moves too is unstable, whatever else changes.
		l.Announce(at, v4, "", "21.0.0.0/16", testdb.Path(fmt.Sprintf("3356 %d 5", 100+i/2), 3356, uint32(100+i/2), 5), func(_ *pb.Route, a *pb.Attributes) { a.Communities = []string{fmt.Sprintf("3356:%d", i)} })
	}
	// Any attribute counts, not only communities.
	for i := range uint32(6) {
		l.Announce(now.Add(-time.Minute+time.Duration(i)*time.Second), v4, "", "22.0.0.0/16", testdb.Path("3356 5", 3356, 5), func(_ *pb.Route, a *pb.Attributes) {
			a.Med, a.OriginatorId, a.Aggregator, a.Other = &i, fmt.Sprintf("10.0.0.%d", i), strconv.FormatUint(uint64(i), 10), []string{strconv.FormatUint(uint64(i), 10)}
		})
	}
	got := l.run()
	require.Len(t, got[detect.KindNoise], 2)
	slices.SortFunc(got[detect.KindNoise], func(a, b metastore.Anomaly) int { return strings.Compare(a.NLRI, b.NLRI) })
	assert.Equal(t, "22.0.0.0/16 had its MED, aggregator and 2 more attributes changed 5 times in 10 minutes without a new path", got[detect.KindNoise][1].Title)
	assert.Equal(t, "20.0.0.0/16 had its communities changed 11 times in 10 minutes without a new path", got[detect.KindNoise][0].Title)
	assert.Equal(t, detect.Info, got[detect.KindNoise][0].Severity)
	require.Len(t, got[detect.KindFlapping], 1)
	assert.Equal(t, "21.0.0.0/16", got[detect.KindFlapping][0].NLRI)
}

// TestRevokedOnPurpose raises nothing about what an administrator did.
func TestRevokedOnPurpose(t *testing.T) {
	l := newLab(t)
	l.cfg.MinRoutes, l.cfg.StormPerMinute, l.cfg.CollectorGrace = 2, 1000, 0
	now := time.Now()
	for i := range 5 {
		l.Announce(now.Add(-9*time.Minute), v4, "", fmt.Sprintf("20.%d.0.0/16", i+1), testdb.Path("3356 5", 3356, 5))
	}
	l.Announce(now.Add(-9*time.Minute), v4, "", "0.0.0.0/0", testdb.Path("3356 5", 3356, 5))
	testdb.Sample(t, l.Store, now.Add(-8*time.Minute), nil)
	require.NoError(t, l.meta.RevokeCollector(t.Context(), "col-1"))
	require.NoError(t, l.Store.Purge(t.Context(), "col-1", nil, now.Add(-time.Minute)))
	testdb.Sample(t, l.Store, now.Add(-30*time.Second), nil)
	assert.Empty(t, l.run())
}

// router announces n prefixes with a next hop, as a router of its own.
func (l *lab) router(name string, i int, location, hop string, n int, up bool) {
	l.t.Helper()
	p := &pb.Peer{Id: name, Source: "bgp", Router: fmt.Sprintf("10.0.1.%d", i), RouterName: name, Address: fmt.Sprintf("10.0.1.%d", i), Asn: 65000, Rib: "adj-in-pre", SessionId: 1}
	f := &testdb.Feed{T: l.t, Store: l.Store, Peer: p}
	for k := range n {
		f.Announce(time.Now().Add(-time.Hour), v4, "", fmt.Sprintf("20.%d.0.0/16", k), testdb.Path("3356 100", 3356, 100), func(_ *pb.Route, a *pb.Attributes) { a.NextHop = hop })
	}
	require.NoError(l.t, l.meta.PeerUp(l.t.Context(), &metastore.Peer{Collector: "col-1", ID: name, Source: "bgp", RouterName: name, Router: p.Router, BGPID: "10.255.1." + strconv.Itoa(i),
		Location: location, Families: []string{}, Since: time.Now().Add(-48 * time.Hour), SessionID: 1}))
	if !up {
		require.NoError(l.t, l.meta.PeerDown(l.t.Context(), &metastore.Peer{Collector: "col-1", ID: name, SessionID: 1}, time.Now().Add(-time.Hour), "gone"))
	}
}

func TestInternalRouting(t *testing.T) {
	l := newLab(t)
	l.cfg.MinRoutes = 3
	require.NoError(t, l.meta.SetAnomalyKind(t.Context(), detect.KindOutlier, true, "admin"))
	d := detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	const edge1, edge2 = "10.255.1.1", "10.255.1.2"
	l.router("edge1", 1, "Frankfurt", edge1, 4, true)
	l.router("edge2", 2, "Amsterdam", edge2, 4, true)
	for i := 3; i < 8; i++ {
		hop := edge1
		if i == 6 {
			hop = edge2
		}
		l.router(fmt.Sprintf("ber%d", i), i, "Berlin", hop, 4, true)
		l.router(fmt.Sprintf("nowhere%d", i), i+10, "", hop, 4, true)
	}
	kinds := func(now time.Time) map[string][]string {
		require.NoError(t, d.Run(t.Context(), now))
		as, err := l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Limit: 100})
		require.NoError(t, err)
		out := map[string][]string{}
		for _, a := range as {
			out[a.Kind] = append(out[a.Kind], a.Title)
		}
		return out
	}
	now := time.Now()
	got := kinds(now)
	assert.Equal(t, []string{"ber6 sends most traffic out at Amsterdam, while others at Berlin use Frankfurt"}, got[detect.KindOutlier], "routers without a location are not compared")
	assert.Empty(t, got[detect.KindEgressShift])
	assert.Empty(t, got[detect.KindEgressDown])

	for i := 3; i < 6; i++ {
		l.router(fmt.Sprintf("ber%d", i), i, "Berlin", edge2, 4, true)
	}
	require.NoError(t, l.meta.PeerDown(t.Context(), &metastore.Peer{Collector: "col-1", ID: "edge1", SessionID: 1}, now, "gone"))
	assert.Empty(t, kinds(now.Add(time.Minute))[detect.KindEgressShift], "whole tables are read every few minutes only")
	got = kinds(now.Add(6 * time.Minute))
	assert.Equal(t, []string{"3 routers moved most routes from edge1 to edge2"}, got[detect.KindEgressShift])
	assert.Equal(t, []string{"5 routers still send traffic to edge1, whose sessions are down"}, got[detect.KindEgressDown])

	// Another name is no other way.
	l.router("edge3", 9, "Paris", "10.255.1.9", 4, true)
	for i := 3; i < 8; i++ {
		l.router(fmt.Sprintf("ber%d", i), i, "Berlin", "10.255.1.9", 4, true)
	}
	before := len(kinds(now.Add(12 * time.Minute))[detect.KindEgressShift])
	require.NoError(t, l.meta.NameRouters(t.Context(), []metastore.RouterName{{Router: "10.0.1.9", Name: "par-edge"}}))
	assert.Len(t, kinds(now.Add(18 * time.Minute))[detect.KindEgressShift], before)

	require.NoError(t, l.meta.SetAnomalyKind(t.Context(), detect.KindEgressDown, false, "me"))
	assert.Empty(t, kinds(now.Add(24 * time.Minute))[detect.KindEgressDown], "turned off, it stays quiet")
}

func TestOwnPrefixesPathsAndUnassignedSpace(t *testing.T) {
	l := newLab(t)
	require.NoError(t, l.meta.SaveASRanges(t.Context(), []metastore.ASRange{{First: 65000, Last: 65010, Name: "Us", Ours: true}}, false))
	now := soon()
	inside := testdb.Path("")
	l.Announce(now.Add(-time.Minute), v4, "", "20.1.0.0/16", inside)
	l.Announce(now.Add(-time.Minute), v4, "", "20.2.0.0/16", inside)
	l.Announce(now.Add(-time.Minute), v4, "", "20.1.5.0/24", inside) // Inside a valid one, as in every network.
	l.Announce(now.Add(-time.Minute), v4, "", "20.3.0.0/16", testdb.Path("2 30 1 10", 2, 30, 1, 10))
	l.Announce(now.Add(-time.Minute), v4, "", "5.5.5.0/24", testdb.Path("2 666", 2, 666))
	require.NoError(t, l.space.Load(strings.NewReader("5.5.0.0/16")))
	roas := func(list string) {
		require.NoError(t, l.rpki.Load(strings.NewReader(`{"roas":[`+list+`],"aspas":[{"customer":10,"providers":[1]},{"customer":30,"providers":[1,2]},{"customer":1,"providers":[0]},{"customer":2,"providers":[0]}]}`)))
	}
	roas(`{"asn":65000,"prefix":"20.1.0.0/16"},{"asn":1,"prefix":"20.2.0.0/16"}`)
	d := detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	titles := func(at time.Time) map[string]string {
		require.NoError(t, d.Run(t.Context(), at))
		as, err := l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Limit: 100})
		require.NoError(t, err)
		out := map[string]string{}
		for _, a := range as {
			out[a.Kind] = strings.TrimPrefix(out[a.Kind]+"\n"+a.Title, "\n")
		}
		return out
	}
	got := titles(now)
	assert.ElementsMatch(t, []string{"Your prefix 20.2.0.0/16 from AS65000 is RPKI invalid, so others may drop it", "a more specific prefix of yours would be RPKI invalid outside your network"},
		strings.Split(got[detect.KindOwnInvalid], "\n"))
	assert.NotContains(t, got, detect.KindOwnUncovered)
	assert.Contains(t, got[detect.KindPathInvalid], "Possible route leak by AS30")
	assert.Equal(t, "AS666 announces a prefix in address space that nobody was given", got[detect.KindUnassigned])
	// Once a router passes it on, it matters.
	out := &testdb.Feed{T: t, Store: l.Store, Peer: &pb.Peer{Id: "o1", Source: "bmp", Router: "10.0.0.2", RouterName: "edge1", Address: "203.0.113.1", Asn: 3356, Rib: "adj-out-post", SessionId: 1}}
	out.Announce(now.Add(-time.Minute), v4, "", "20.1.5.0/24", inside)
	assert.Contains(t, titles(now.Add(6 * time.Minute))[detect.KindOwnInvalid], "Your prefix 20.1.5.0/24 from AS65000")
	roas(`{"asn":1,"prefix":"20.2.0.0/16"}`)
	got = titles(now.Add(12 * time.Minute))
	assert.Equal(t, "Your prefix 20.1.0.0/16 has lost its ROA", got[detect.KindOwnUncovered])
}

// Whoever looks only at their own networks hears nothing of others.
func TestScope(t *testing.T) {
	l := newLab(t)
	l.cfg.FlapChanges = 5
	require.NoError(t, l.meta.SaveASRanges(t.Context(), []metastore.ASRange{{First: 100, Last: 100, Name: "Us", Ours: true}}, false))
	require.NoError(t, l.rpki.Load(strings.NewReader(`{"roas":[{"asn":1,"prefix":"40.0.0.0/8","maxLength":8}],"aspas":[{"customer":10,"providers":[1]},{"customer":30,"providers":[1,2]},{"customer":1,"providers":[0]},{"customer":2,"providers":[0]}]}`)))
	require.NoError(t, l.space.Load(strings.NewReader("5.5.0.0/16")))
	old, now := time.Now().Add(-5*time.Hour), time.Now().Add(-time.Minute)
	path := func(as ...uint32) func(*pb.Route, *pb.Attributes) {
		return testdb.Path(strings.Trim(fmt.Sprint(as), "[]"), as...)
	}
	// Ours by its origin, ours by the list, and of others.
	l.Announce(old, v4, "", "11.0.0.0/16", path(100, 3356, 100)) // Our number is also in front of every path.
	l.Announce(old, v4, "", "12.0.0.0/16", path(100, 3356, 700))
	l.Announce(old, v4, "", "13.0.0.0/16", path(100, 3356, 800))
	for _, p := range []string{"11.0", "12.0", "13.0"} {
		l.Announce(now, v4, "", p+".0.0/16", path(100, 3356, 666))
		l.Announce(now, v4, "", p+".7.0/24", path(100, 3356, 667))
	}
	for i, p := range []string{"11", "12", "13"} {
		l.Announce(now, v4, "", p+".1.0.0/16", path(3356, 9000+uint32(i), 1299, 5))
		l.Announce(now, v4, "", p+".2.0.0/16", path(100, 2, 30, 1, 10))
	}
	l.Announce(now, v4, "", "11.0.8.0/24", path(100, 701))           // Our customer has a part of ours.
	l.Announce(now, v4, "", "14.0.0.0/16", path(3356, 100, 1299, 5)) // We leak.
	l.Announce(now, v4, "", "40.1.0.0/16", path(3356, 100))
	l.Announce(now, v4, "", "40.2.0.0/16", path(3356, 101))
	l.Announce(now, v4, "", "5.5.1.0/24", path(3356, 101))
	l.Announce(now, v4, "", "10.1.0.0/16", path(3356, 101)) // About our filters.
	for i := range uint32(12) {
		at := time.Now().Add(-2*time.Minute + time.Duration(i)*time.Second)
		for n, p := range []string{"12.3.0.0/16", "13.3.0.0/16"} {
			l.Announce(at, v4, "", p, path(3356, 50+i, 5))
			l.Announce(at, v4, "", fmt.Sprintf("%d.4.0.0/16", 12+n), path(3356, 5), func(_ *pb.Route, a *pb.Attributes) { a.Med = &i })
		}
		if i%2 == 0 { // A withdrawal has no path, which does not make it ours.
			l.Announce(at, v4, "", "13.5.0.0/16", path(3356, 5))
		} else {
			l.Withdraw(at, v4, "", "13.5.0.0/16")
		}
		l.Announce(at, "vpnv4", "65000:1", "10.9.0.0/16", path(50+i, 5))
	}
	d := detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	open := func(at time.Time) []string {
		t.Helper()
		require.NoError(t, d.Run(t.Context(), at))
		as, err := l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Limit: 100})
		require.NoError(t, err)
		var out []string
		for _, a := range as {
			out = append(out, a.Kind+" "+strings.Fields(a.NLRI + " " + a.Title)[0]+" "+a.Title)
		}
		return out
	}
	has := func(all []string, kind, what string) bool {
		return slices.ContainsFunc(all, func(s string) bool { return strings.HasPrefix(s, kind+" ") && strings.Contains(s, what) })
	}
	mine := []netip.Prefix{netip.MustParsePrefix("11.0.0.0/8"), netip.MustParsePrefix("12.0.0.0/8")}
	type want struct{ kind, what string }
	ours := []want{
		{detect.KindOriginChange, "11.0.0.0/16"}, {detect.KindOriginChange, "12.0.0.0/16"}, {detect.KindSubPrefix, "11.0.7.0/24"}, {detect.KindSubPrefix, "12.0.7.0/24"},
		{detect.KindRouteLeak, "AS9000,"}, {detect.KindRouteLeak, "AS9001,"}, {detect.KindRouteLeak, "AS100,"}, {detect.KindRPKIInvalid, "AS100 "},
		{detect.KindFlapping, "12.3.0.0/16"}, {detect.KindNoise, "12.4.0.0/16"}, {detect.KindFlapping, "10.9.0.0/16"},
		{detect.KindHygiene, "rr1"}, {detect.KindPathInvalid, "AS30"},
	}
	others := []want{
		{detect.KindOriginChange, "13.0.0.0/16"}, {detect.KindSubPrefix, "13.0.7.0/24"}, {detect.KindRouteLeak, "AS9002,"}, {detect.KindRPKIInvalid, "AS101 "},
		{detect.KindFlapping, "13.3.0.0/16"}, {detect.KindNoise, "13.4.0.0/16"}, {detect.KindFlapping, "13.5.0.0/16"}, {detect.KindUnassigned, "AS101 "},
	}
	expect := func(all []string, ws []want, yes bool) {
		t.Helper()
		for _, w := range ws {
			assert.Equal(t, yes, has(all, w.kind, w.what), "%s %s in\n%s", w.kind, w.what, strings.Join(all, "\n"))
		}
	}
	all := open(soon())
	expect(all, ours, true)
	assert.False(t, has(all, detect.KindSubPrefix, "11.0.8.0/24"))
	expect(all, others, true)

	// Narrowing it closes what is about others, and finds no more of that.
	require.NoError(t, l.meta.SetAnomalyScope(t.Context(), metastore.ScopeMine, mine, "me"))
	all = open(soon())
	expect(all, ours, true)
	expect(all, others, false)

	// The same without anything found before.
	as, err := l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Limit: 100})
	require.NoError(t, err)
	for _, a := range as {
		_, err := l.meta.UpdateAnomaly(t.Context(), a.ID, "resolved", "", "me")
		require.NoError(t, err)
	}
	d = detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	all = open(soon())
	expect(all, ours, true)
	expect(all, others, false)

	as, err = l.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Kind: detect.KindPathInvalid, Limit: 9})
	require.NoError(t, err)
	require.Len(t, as, 1)
	assert.Contains(t, string(as[0].Details), `["11.2.0.0/16", "12.2.0.0/16"]`, "it counts only our routes")

	// One kind can look further than the others.
	require.NoError(t, l.meta.LimitAnomalyKind(t.Context(), detect.KindFlapping, metastore.ScopeAll, "me"))
	d = detect.New(l.Store, l.meta, l.rpki, &l.space, l.cfg, quiet)
	all = open(soon())
	expect(all, []want{{detect.KindFlapping, "13.3.0.0/16"}}, true)
	expect(all, []want{{detect.KindNoise, "13.4.0.0/16"}, {detect.KindRouteLeak, "AS9002,"}}, false)
}
