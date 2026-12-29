package metastore_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func session(id, table int64) *metastore.Peer {
	return &metastore.Peer{Collector: "c1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "r1", Address: "10.0.0.1", RIB: "adj-in-pre",
		Families: []string{"vpnv4"}, Since: time.Now(), SessionID: id, TableID: table}
}

func only(t *testing.T, s *metastore.Store) *metastore.Peer {
	t.Helper()
	ps, err := s.Peers(t.Context())
	require.NoError(t, err)
	require.Len(t, ps, 1)
	return &ps[0]
}

func TestKeptTables(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	require.NoError(t, s.PeerUp(ctx, session(5, 0)))
	assert.Equal(t, int64(5), only(t, s).TableID, "a session has a table of its own")

	dropped := time.Now().Truncate(time.Millisecond)
	require.NoError(t, s.PeerKept(ctx, session(4, 4), dropped, "old news"))
	assert.True(t, only(t, s).Up)
	for range 2 {
		require.NoError(t, s.PeerKept(ctx, session(5, 5), dropped, "hold timer"))
	}
	p := only(t, s)
	assert.False(t, p.Up)
	assert.Equal(t, int64(1), p.Flaps)
	assert.Equal(t, "hold timer", p.DownReason)
	require.NotNil(t, p.HeldSince)
	assert.WithinDuration(t, dropped, *p.HeldSince, 0)

	require.NoError(t, s.PeerUp(ctx, session(7, 5)))
	p = only(t, s)
	assert.True(t, p.Up)
	assert.Equal(t, int64(5), p.TableID)
	assert.Nil(t, p.HeldSince)

	require.NoError(t, s.PeerKept(ctx, session(7, 5), dropped, ""))
	require.NoError(t, s.TableLost(ctx, session(5, 5)), "of an earlier session")
	assert.NotNil(t, only(t, s).HeldSince)
	require.NoError(t, s.TableLost(ctx, session(7, 5)))
	assert.Nil(t, only(t, s).HeldSince)
}

// While an upgrade rolls out, or after a step back, the server before this one
// records sessions in the same database.
func TestOlderServerRecordsASession(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	require.NoError(t, s.PeerUp(ctx, session(5, 0)))
	require.NoError(t, s.PeerKept(ctx, session(5, 5), time.Now(), ""))
	require.NoError(t, s.PeerUp(ctx, session(7, 5)))
	up := `UPDATE peers SET up = true, since = now(), session_id = $1, down_reason = '', synced = false WHERE collector = 'c1' AND id = 'p1' AND session_id < $1`
	_, err := s.Pool().Exec(ctx, up, 9)
	require.NoError(t, err)
	assert.Equal(t, int64(9), only(t, s).TableID)
	require.NoError(t, s.PeerUp(ctx, session(10, 9)))
	require.NoError(t, s.PeerKept(ctx, session(10, 9), time.Now(), ""))
	_, err = s.Pool().Exec(ctx, up, 11)
	require.NoError(t, err)
	_, err = s.Pool().Exec(ctx, "UPDATE peers SET up = false, since = now(), flaps = flaps + 1, synced = true, leftover = false WHERE collector = 'c1' AND id = 'p1' AND session_id = 11 AND up")
	require.NoError(t, err)
	assert.Nil(t, only(t, s).HeldSince, "it withdrew the routes")
}

// The collector may still go on with a kept table. Only it can say that the
// table is lost, and then the routes are withdrawn.
func TestRemovedWhileKept(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	require.NoError(t, s.PeerUp(ctx, session(5, 0)))
	require.NoError(t, s.PeerKept(ctx, session(5, 5), time.Now(), ""))
	n, err := s.RemovePeers(ctx, "r1", "", "", "ann")
	require.NoError(t, err)
	assert.Zero(t, n)
	require.NoError(t, s.TableLost(ctx, session(5, 5)))
	n, err = s.RemovePeers(ctx, "r1", "", "", "ann")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestSessionsNobodyVouchesForWhileKept(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	require.NoError(t, s.PeerUp(ctx, session(5, 0)))
	require.NoError(t, s.PeerKept(ctx, session(5, 5), time.Now(), ""))
	_, orphaned, err := s.Stale(ctx, 0)
	require.NoError(t, err)
	assert.Empty(t, orphaned, "its collector is there")
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 6}))
	_, orphaned, err = s.Stale(ctx, 0)
	require.NoError(t, err)
	assert.Len(t, orphaned, 1)
	require.NoError(t, s.TableLost(ctx, &orphaned[0]))
	_, orphaned, err = s.Stale(ctx, 0)
	require.NoError(t, err)
	assert.Empty(t, orphaned)
}

func TestMissingRoutesWait(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	require.NoError(t, s.PeerUp(ctx, session(5, 0)))
	keys := []uint64{1, 1<<64 - 1}
	for range 2 {
		require.NoError(t, s.QueueMissing(ctx, "c1", "p1", 9, keys), "a batch can come twice")
	}
	require.NoError(t, s.QueueMissing(ctx, "c1", "p1", 8, []uint64{3}))
	ms, err := s.Missing(ctx, 10, 100)
	require.NoError(t, err)
	require.Len(t, ms, 2)
	assert.Equal(t, keys, ms[0].Keys)
	assert.Equal(t, int64(9), ms[0].Seq)
	assert.False(t, ms[0].Covered)
	require.NoError(t, s.MissingDone(ctx, ms[:1]))
	ms, err = s.Missing(ctx, 10, 100)
	require.NoError(t, err)
	require.Len(t, ms, 1)
	assert.Equal(t, []uint64{3}, ms[0].Keys)

	for i := range 4 {
		require.NoError(t, s.QueueMissing(ctx, "c1", "p1", int64(10+i), []uint64{1, 2, 3}))
	}
	for _, x := range []struct{ lists, keys, want int }{{2, 100, 2}, {10, 1, 1}, {10, 4, 2}, {10, 5, 3}, {10, 100, 5}} {
		ms, err = s.Missing(ctx, x.lists, x.keys)
		require.NoError(t, err)
		assert.Len(t, ms, x.want, "%+v", x)
	}
}
