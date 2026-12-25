package detect_test

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	t    *testing.T
	meta *metastore.Store
	rpki *rpki.Validator
	cfg  detect.Config
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{t: t, Feed: &testdb.Feed{T: t, Store: testdb.Routes(t), Peer: rr}, meta: testdb.Meta(t), rpki: &rpki.Validator{}, cfg: detect.DefaultConfig()}
	require.NoError(t, l.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, l.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", Families: []string{}, Since: time.Now().Add(-48 * time.Hour), SessionID: 1}))
	return l
}

func (l *lab) run() map[string][]metastore.Anomaly {
	l.t.Helper()
	require.NoError(l.t, detect.New(l.Store, l.meta, l.rpki, l.cfg, quiet).Run(l.t.Context(), time.Now()))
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
	assert.Len(t, got[detect.KindRPKIInvalid], 1)
	assert.Contains(t, got[detect.KindRPKIInvalid][0].Title, "AS666 announces a prefix")
	assert.Contains(t, string(got[detect.KindRPKIInvalid][0].Details), "rr1")

	assert.Len(t, l.run()[detect.KindOriginChange], 2, "a second pass reports nothing twice")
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
	assert.Len(t, got[detect.KindDefaultLost], 1)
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
	require.NoError(t, l.Store.SampleCounts(ctx, now.Add(-8*time.Minute), nil))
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
	require.NoError(t, l.Store.SampleCounts(ctx, now.Add(-30*time.Second), nil))

	p := &metastore.Peer{Collector: "col-1", ID: "p2", RouterName: "pe9", Families: []string{}}
	for i := range int64(3) {
		p.SessionID, p.Since = i+1, now.Add(-time.Duration(10-i)*time.Minute)
		require.NoError(t, l.meta.PeerUp(ctx, p))
		require.NoError(t, l.meta.PeerDown(ctx, p, p.Since.Add(time.Second), "hold timer"))
	}
	require.NoError(t, l.meta.CollectorOffline(ctx, "col-1"))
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
