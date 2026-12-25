package jobs_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/detect"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func TestRunner(t *testing.T) {
	ctx := t.Context()
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: old.Add(time.Minute).UnixNano()}))
	// p1 did not return after the collector restarted. p2 did, but never sent
	// End-of-RIB, and one of its old routes is gone.
	peer := func(id string, session time.Time) *testdb.Feed {
		require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: id, Families: []string{}, Since: session, SessionID: session.UnixNano()}))
		return &testdb.Feed{T: t, Store: routes, Peer: &pb.Peer{Id: id, SessionId: uint64(session.UnixNano())}}
	}
	peer("p1", old).Announce(old, "ipv4-unicast", "", "10.1.0.0/16")
	peer("p2", old).Announce(old, "ipv4-unicast", "", "10.2.0.0/16")
	peer("p2", old.Add(2*time.Minute)).Announce(old.Add(3*time.Minute), "ipv4-unicast", "", "10.3.0.0/16")

	box, err := alert.NewBox("")
	require.NoError(t, err)
	sender, err := alert.NewSender(nil, alert.KafkaConfig{})
	require.NoError(t, err)
	r := &jobs.Runner{Alerts: alert.NewDispatcher(routes, meta, box, sender, prometheus.NewRegistry(), log), Routes: routes, Meta: meta, Detector: detect.New(routes, meta, &rpki.Validator{}, detect.DefaultConfig(), log), Retention: time.Hour, Log: log}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- r.Run(runCtx) }()
	require.Eventually(t, func() bool {
		rs, _, err := routes.Routes(ctx, &routestore.Filter{}, "", 10)
		k, err2 := routes.LastKeyframe(ctx)
		return err == nil && err2 == nil && len(rs) == 1 && rs[0].NLRI == "10.3.0.0/16" && !k.IsZero()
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
	require.Error(t, r.SweepStale(t.Context(), time.Now()))
	meta.Close()
	require.Error(t, r.SweepStale(t.Context(), time.Now()))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	assert.NoError(t, r.Run(ctx), "keeps trying to lead until told to stop")
}
