package jobs_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/bogons"
	"github.com/jvoss/bgpexplorer/internal/detect"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/monitor"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var keep = routestore.Retention{Days: 30, DailySnapshots: 7, StatsDays: 60}

func TestRunner(t *testing.T) {
	ctx := t.Context()
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: old.Add(time.Minute).UnixNano()}))
	// p1 did not return after the collector restarted. p2 did, but never sent
	// End-of-RIB, and one of its old routes is gone.
	peer := func(id string, session time.Time) *testdb.Feed {
		require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: id, RouterName: id, Families: []string{}, Since: session, SessionID: session.UnixNano()}))
		return &testdb.Feed{T: t, Store: routes, Peer: &pb.Peer{Id: id, SessionId: uint64(session.UnixNano())}}
	}
	peer("p1", old).Announce(old, "ipv4-unicast", "", "10.1.0.0/16")
	peer("p2", old).Announce(old, "ipv4-unicast", "", "10.2.0.0/16")
	peer("p2", old.Add(2*time.Minute)).Announce(old.Add(3*time.Minute), "ipv4-unicast", "", "10.3.0.0/16")

	box, err := alert.NewBox("")
	require.NoError(t, err)
	sender, err := alert.NewSender(nil, alert.KafkaConfig{})
	require.NoError(t, err)
	r := &jobs.Runner{Stale: time.Millisecond, Monitors: monitor.New(routes, meta, nil, log), Alerts: alert.NewDispatcher(routes, meta, box, sender, prometheus.NewRegistry(), log), Routes: routes, Meta: meta, Detector: detect.New(routes, meta, &rpki.Validator{}, &bogons.Set{}, detect.DefaultConfig(), log), Retention: keep, Log: log}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- r.Run(runCtx) }()
	require.Eventually(t, func() bool {
		rs, _, err := routes.Routes(ctx, &routestore.Filter{}, "", 10)
		k, err2 := routes.LastKeyframe(ctx)
		ps, err3 := meta.Peers(ctx) // The sweep marks the session last.
		return err == nil && err2 == nil && err3 == nil && len(ps) == 2 && ps[1].Synced && !ps[0].Up && len(rs) == 1 && rs[0].NLRI == "10.3.0.0/16" && !k.IsZero()
	}, 20*time.Second, 50*time.Millisecond)
	cancel()
	require.NoError(t, <-done)

	ps, err := meta.Peers(ctx)
	require.NoError(t, err)
	assert.False(t, ps[0].Up)
	assert.True(t, ps[1].Up)
	assert.True(t, ps[1].Synced)
	first, err := routes.LastKeyframe(ctx)
	require.NoError(t, err)
	require.NoError(t, r.Keyframe(ctx, time.Now()))
	again, err := routes.LastKeyframe(ctx)
	require.NoError(t, err)
	assert.Equal(t, first, again, "one keyframe per day")
}

func TestRunnerSurvivesOutages(t *testing.T) {
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := &jobs.Runner{Routes: routes, Meta: meta, Log: log}
	require.NoError(t, routes.Close())
	require.Error(t, r.Keyframe(t.Context(), time.Now()))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "c", BootID: 1}))
	require.NoError(t, meta.PeerUp(t.Context(), &metastore.Peer{Collector: "c", ID: "p", Families: []string{}, Since: old, SessionID: old.UnixNano()}))
	r.Stale = time.Millisecond
	require.NoError(t, r.SweepStale(t.Context(), time.Now()))
	require.NoError(t, meta.QueueSweep(t.Context(), &metastore.Sweep{Collector: "c", PeerID: "p", Before: 2, Seq: 2}, false))
	require.Error(t, r.Withdraw(t.Context(), time.Now()))
	meta.Close()
	require.Error(t, r.Withdraw(t.Context(), time.Now()))
	require.Error(t, r.SweepStale(t.Context(), time.Now()))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	assert.NoError(t, r.Run(ctx), "keeps trying to lead until told to stop")
}

// Two collectors watch one router. History must hold one copy, survive the
// loss of either collector, and not show the change as a change of routes.
func TestRedundantCollectors(t *testing.T) {
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	ctx := t.Context()
	r := &jobs.Runner{Routes: routes, Meta: meta, Retention: keep, Grace: time.Microsecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	start := time.Now()
	seq := uint64(0)
	put := func(collector, prefix, path string, withdrawn bool) {
		t.Helper()
		idle, err := meta.StandbyPeers(ctx, collector)
		require.NoError(t, err)
		seq++
		p := netip.MustParsePrefix(prefix)
		require.NoError(t, routes.Insert(ctx, collector, &pb.Batch{BootId: 1, Seq: seq, Attributes: []*pb.Attributes{{AsPath: path, NextHop: "192.0.2.1"}},
			Peers:  []*pb.Peer{{Id: "p", Source: "bgp", Router: "10.0.0.1", RouterName: "pe1", Address: "10.0.0.1", Rib: "adj-in-pre", SessionId: 1}},
			Routes: []*pb.Route{{Seq: uint64(time.Now().UnixNano()), Family: "ipv4-unicast", Nlri: prefix, Addr: p.Addr().AsSlice(), PrefixLen: uint32(p.Bits()), Withdrawn: withdrawn}}}, idle))
	}
	up := func(collector string) {
		t.Helper()
		require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: collector, BootID: 1}))
		require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: collector, ID: "p", Source: "bgp", Router: "10.0.0.1", RouterName: "pe1", Address: "10.0.0.1",
			RIB: "adj-in-pre", Families: []string{"ipv4-unicast"}, Since: time.Now(), SessionID: time.Now().UnixNano()}))
		require.NoError(t, r.Speakers(ctx, time.Now()))
	}
	state := func(at time.Time) []string {
		t.Helper()
		cs, err := meta.Standbys(ctx, at)
		require.NoError(t, err)
		f := routestore.Filter{At: at}
		for _, c := range cs {
			f.Skip = append(f.Skip, routestore.View(c))
		}
		rs, _, err := routes.Routes(ctx, &f, "", 10)
		require.NoError(t, err)
		out := []string{}
		for i := range rs {
			out = append(out, rs[i].Collector+" "+rs[i].NLRI+" "+rs[i].ASPath)
		}
		return out
	}
	changes := func() int {
		t.Helper()
		rs, err := routes.History(ctx, &routestore.Filter{}, start.Add(-time.Hour), time.Now().Add(time.Hour), 0, 0, 100)
		require.NoError(t, err)
		return len(rs)
	}

	up("c1")
	up("c2")
	for _, c := range []string{"c1", "c2"} {
		put(c, "10.1.0.0/16", "65001", false)
		put(c, "10.2.0.0/16", "65001", false)
	}
	assert.Equal(t, []string{"c1 10.1.0.0/16 65001", "c1 10.2.0.0/16 65001"}, state(time.Time{}))
	all, _, err := routes.Routes(ctx, &routestore.Filter{}, "", 10)
	require.NoError(t, err)
	assert.Len(t, all, 4, "the live table holds both copies")
	assert.Equal(t, 2, changes(), "history holds one")
	ps, err := meta.Peers(ctx)
	require.NoError(t, err)
	assert.Equal(t, []bool{false, true}, []bool{ps[0].Standby(), ps[1].Standby()})
	assert.EqualValues(t, 2, ps[0].LiveCopies)
	require.NoError(t, r.Keyframe(ctx, time.Now()))
	before := time.Now()
	time.Sleep(5 * time.Millisecond)

	// The first collector dies without a word about its peers.
	require.NoError(t, meta.CollectorOffline(ctx, "c1", ""))
	require.NoError(t, r.Speakers(ctx, time.Now()))
	after := time.Now()
	time.Sleep(5 * time.Millisecond)
	put("c2", "10.2.0.0/16", "", true)
	put("c2", "10.3.0.0/16", "65003", false)
	assert.Equal(t, []string{"c1 10.1.0.0/16 65001", "c1 10.2.0.0/16 65001"}, state(before))
	assert.Equal(t, []string{"c2 10.1.0.0/16 65001", "c2 10.2.0.0/16 65001"}, state(after), "the new speaker's table is in history")
	assert.Equal(t, []string{"c2 10.1.0.0/16 65001", "c2 10.3.0.0/16 65003"}, state(time.Now()))
	assert.Equal(t, 4, changes())
	idle := []routestore.View{{Collector: "c2", PeerID: "p"}}
	now := []routestore.View{{Collector: "c1", PeerID: "p"}}
	d, err := routes.Diff(ctx, &routestore.Filter{}, before, after, idle, now, 10)
	require.NoError(t, err)
	assert.Empty(t, d, "another collector took over, but no route changed")
	d, err = routes.Diff(ctx, &routestore.Filter{}, before, time.Now(), idle, now, 10)
	require.NoError(t, err)
	assert.Len(t, d, 2)

	// It returns, and does not take over again.
	up("c1")
	put("c1", "10.2.0.0/16", "", true) // Of which only the live table hears.
	assert.Equal(t, []string{"c2 10.1.0.0/16 65001", "c2 10.3.0.0/16 65003"}, state(time.Time{}))

	// A table sample counts the router once, and a snapshot leaves out copies.
	require.NoError(t, routes.SampleCounts(ctx, time.Now(), now))
	sizes, err := routes.Sizes(ctx, routestore.SeriesFilter{From: start.Add(-time.Hour), To: time.Now().Add(time.Hour), Step: time.Minute})
	require.NoError(t, err)
	require.Len(t, sizes, 1)
	assert.EqualValues(t, 2, sizes[0].Routes)

	// The second one leaves, and the first speaks again. What it said long ago
	// and did not take back in public must not come to life.
	put("c1", "10.3.0.0/16", "65003", false)
	time.Sleep(1100 * time.Millisecond) // A copy leaves alone what arrived in the last second.
	require.NoError(t, meta.CollectorOffline(ctx, "c2", ""))
	require.NoError(t, r.Speakers(ctx, time.Now()))
	want := []string{"c1 10.1.0.0/16 65001", "c1 10.3.0.0/16 65003"}
	assert.Equal(t, want, state(time.Time{}))
	assert.Equal(t, want, state(time.Now()))
	assert.Equal(t, []string{"c1 10.1.0.0/16 65001", "c1 10.2.0.0/16 65001"}, state(before), "the past stays")
	d, err = routes.Diff(ctx, &routestore.Filter{}, after, time.Now(), now, idle, 10)
	require.NoError(t, err)
	assert.Len(t, d, 2, "one route went and one came")
	require.NoError(t, routes.Handover(ctx, []routestore.Takeover{{View: routestore.View{Collector: "c1", PeerID: "p"}, Since: time.Now().Add(-time.Microsecond)}}))
	assert.Equal(t, want, state(time.Now()), "a repeated copy changes nothing")

	// To remove the one that stands by is no change of the network either.
	up("c2")
	put("c2", "10.1.0.0/16", "65001", false)
	n := changes()
	require.NoError(t, meta.CollectorOffline(ctx, "c2", ""))
	require.NoError(t, meta.DeleteCollector(ctx, "c2"))
	require.NoError(t, r.Withdraw(ctx, time.Now()))
	assert.Equal(t, n, changes(), "history shows no withdrawal")
	assert.Equal(t, want, state(time.Now()))
	all, _, err = routes.Routes(ctx, &routestore.Filter{}, "", 10)
	require.NoError(t, err)
	assert.Len(t, all, 2, "its copies are gone")
	// The other one is alone, so its routes are gone for everybody.
	require.NoError(t, meta.CollectorOffline(ctx, "c1", ""))
	require.NoError(t, meta.RevokeCollector(ctx, "c1"))
	require.NoError(t, r.Withdraw(ctx, time.Now()))
	assert.Empty(t, state(time.Now().Add(time.Millisecond)))
	assert.Greater(t, changes(), n)
}

// After an outage of the server, a collector sends what it kept. Until then
// nobody may decide what has become of its routers.
func TestReplayAfterAnOutage(t *testing.T) {
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	ctx := t.Context()
	r := &jobs.Runner{Routes: routes, Meta: meta, Stale: time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	first, boot := time.Now().Add(-3*time.Hour), time.Now().Add(-time.Hour)
	up := func(id string, session time.Time) *testdb.Feed {
		require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: id, RouterName: id, Families: []string{}, Since: session, SessionID: session.UnixNano()}))
		return &testdb.Feed{T: t, Store: routes, Peer: &pb.Peer{Id: id, SessionId: uint64(session.UnixNano())}}
	}
	sweep := func() []string {
		time.Sleep(5 * time.Millisecond)
		require.NoError(t, r.SweepStale(ctx, time.Now()))
		require.NoError(t, r.Withdraw(ctx, time.Now()))
		rs, _, err := routes.Routes(ctx, &routestore.Filter{}, "", 10)
		require.NoError(t, err)
		out := []string{}
		for i := range rs {
			out = append(out, rs[i].NLRI)
		}
		return out
	}
	online := func(boot time.Time) {
		require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: boot.UnixNano()}))
	}
	online(first)
	up("p1", first.Add(time.Minute)).Announce(first.Add(2*time.Minute), "ipv4-unicast", "", "10.1.0.0/16")
	online(boot)
	require.NoError(t, meta.CollectorBehind(ctx, "col-1"))
	r.Stale = time.Minute
	assert.Len(t, sweep(), 1, "it is still sending what it kept")
	r.Stale = time.Millisecond
	assert.Empty(t, sweep(), "too long")
	// Now the news of an hour ago arrives after all.
	f := up("p1", boot.Add(time.Second))
	f.Announce(boot.Add(2*time.Second), "ipv4-unicast", "", "10.1.0.0/16")
	assert.Equal(t, []string{"10.1.0.0/16"}, sweep())
	f.Announce(boot.Add(3*time.Second), "ipv4-unicast", "", "10.2.0.0/16")
	assert.Equal(t, []string{"10.1.0.0/16", "10.2.0.0/16"}, sweep(), "the table came in parts")
}

func TestStatsStayCoarse(t *testing.T) {
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &testdb.Feed{T: t, Store: routes, Peer: &pb.Peer{Id: "p", RouterName: "pe1", SessionId: 1}}
	for i := range 50 {
		feed.Announce(time.Now(), "ipv4-unicast", "", netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i), 0, 0}), 16).String())
	}
	require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	for _, id := range []string{"p", "q", "r"} {
		require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: "c1", ID: id, RouterName: "pe" + id, Families: []string{}, Since: time.Now(), SessionID: 1}))
	}
	reg := prometheus.NewRegistry()
	r := &jobs.Runner{Routes: routes, Meta: meta, Retention: keep, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Stats: jobs.NewStats(reg),
		Detector: detect.New(routes, meta, &rpki.Validator{}, &bogons.Set{}, detect.DefaultConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))}
	r.Alerts = idleAlerts(t, routes, meta)
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	read := func(name string) (sum float64, series int) {
		ms, err := reg.Gather()
		require.NoError(t, err)
		for _, m := range ms {
			if m.GetName() == name {
				for _, x := range m.GetMetric() {
					sum += x.GetGauge().GetValue()
				}
				return sum, len(m.GetMetric())
			}
		}
		return 0, 0
	}
	require.Eventually(t, func() bool { v, n := read("bgpx_routes"); return v == 50 && n == 1 }, 20*time.Second, 50*time.Millisecond)
	v, _ := read("bgpx_sessions")
	assert.InDelta(t, 3, v, 0)
	allowed := map[string]bool{"family": true, "collector": true, "state": true, "severity": true}
	ms, err := reg.Gather()
	require.NoError(t, err)
	for _, m := range ms {
		for _, x := range m.GetMetric() {
			for _, l := range x.GetLabel() {
				assert.True(t, allowed[l.GetName()], "%s has the label %s, which may grow with the network", m.GetName(), l.GetName())
			}
		}
	}
	cancel()
	require.NoError(t, <-done)
	_, n := read("bgpx_routes")
	assert.Zero(t, n, "a replica that no longer leads reports nothing old")
}

func idleAlerts(t *testing.T, routes *routestore.Store, meta *metastore.Store) *alert.Dispatcher {
	t.Helper()
	box, err := alert.NewBox("")
	require.NoError(t, err)
	sender, err := alert.NewSender(nil, alert.KafkaConfig{})
	require.NoError(t, err)
	return alert.NewDispatcher(routes, meta, box, sender, prometheus.NewRegistry(), slog.New(slog.NewTextHandler(io.Discard, nil)))
}
