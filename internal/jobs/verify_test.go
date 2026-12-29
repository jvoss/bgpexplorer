package jobs_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func TestVerifyTables(t *testing.T) {
	ctx := t.Context()
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	reg := prometheus.NewRegistry()
	r := &jobs.Runner{Routes: routes, Meta: meta, Stats: jobs.NewStats(reg), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	begin, back := time.Now().Add(-time.Hour), time.Now().Add(-10*time.Minute)
	require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	record := func(id string, since time.Time) *metastore.Peer {
		return &metastore.Peer{Collector: "col-1", ID: id, RouterName: id, Families: []string{}, Since: since, SessionID: since.UnixNano(), TableID: begin.UnixNano()}
	}
	// peer has two routes, and its table went on in a second session. The
	// collector counts some number of them at a time.
	peer := func(id string, counts uint64, at time.Time) *testdb.Feed {
		t.Helper()
		require.NoError(t, meta.PeerUp(ctx, record(id, begin)))
		f := &testdb.Feed{T: t, Store: routes, Peer: &pb.Peer{Id: id, SessionId: uint64(begin.UnixNano())}}
		f.Announce(begin.Add(time.Second), "ipv4-unicast", "", "10.1.0.0/16")
		f.Announce(begin.Add(time.Second), "ipv4-unicast", "", "10.2.0.0/16")
		require.NoError(t, meta.PeerKept(ctx, record(id, begin), back.Add(-time.Second), "gone"))
		require.NoError(t, meta.PeerUp(ctx, record(id, back)))
		require.NoError(t, meta.PeerSynced(ctx, "col-1", id, back.UnixNano(), back.Add(time.Second)))
		require.NoError(t, routes.SaveSizes(ctx, "col-1", uint64(at.UnixNano()), []routestore.Size{{PeerID: id}, {PeerID: id, Family: "ipv4-unicast", Routes: counts}}))
		return f
	}
	verify := func() (mismatches float64, renew []string) {
		t.Helper()
		require.NoError(t, r.VerifyTables(ctx, time.Now()))
		ms, err := reg.Gather()
		require.NoError(t, err)
		for _, m := range ms {
			if m.GetName() == "bgpx_table_mismatches_total" {
				require.Equal(t, dto.MetricType_COUNTER, m.GetType())
				assert.Empty(t, m.GetMetric()[0].GetLabel())
				mismatches = m.GetMetric()[0].GetCounter().GetValue()
			}
		}
		rs, err := meta.Renewals(ctx, "col-1")
		require.NoError(t, err)
		for _, x := range rs {
			renew = append(renew, x.PeerID)
		}
		return mismatches, renew
	}
	at := back.Add(time.Minute)
	peer("right", 2, at)
	n, renew := verify()
	assert.Zero(t, n)
	assert.Empty(t, renew)

	peer("short", 3, at)
	peer("long", 1, at)
	n, renew = verify()
	assert.InDelta(t, 2, n, 0)
	assert.ElementsMatch(t, []string{"short", "long"}, renew)
	n, _ = verify()
	assert.InDelta(t, 2, n, 0, "each is checked once")

	// These changed after the collector counted. That can explain a difference.
	peer("busy", 3, at).Announce(at.Add(time.Second), "ipv4-unicast", "", "10.3.0.0/16")
	n, _ = verify()
	assert.InDelta(t, 2, n, 0)
	peer("busy too", 5, at).Announce(at.Add(time.Second), "ipv4-unicast", "", "10.3.0.0/16")
	n, _ = verify()
	assert.InDelta(t, 3, n, 0, "but not so much of it")

	peer("missing", 1, at)
	require.NoError(t, meta.QueueMissing(ctx, "col-1", "missing", at.UnixNano(), []uint64{1}))
	peer("swept", 1, at)
	require.NoError(t, meta.QueueSweep(ctx, &metastore.Sweep{Collector: "col-1", PeerID: "swept", Before: 1, Seq: 1}, false))
	n, _ = verify()
	assert.InDelta(t, 3, n, 0, "routes are still being withdrawn")
	require.NoError(t, r.Withdraw(ctx, time.Now()))
	n, renew = verify()
	assert.InDelta(t, 5, n, 0)
	assert.Contains(t, renew, "swept")

	// A new table ends it.
	require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: "short", RouterName: "short", Families: []string{}, Since: time.Now(), SessionID: time.Now().UnixNano()}))
	_, renew = verify()
	assert.NotContains(t, renew, "short")
}
