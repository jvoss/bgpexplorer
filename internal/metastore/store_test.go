package metastore_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func TestAccounts(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	require.NoError(t, s.Migrate(ctx), "migrations can run again")
	u, err := s.CreateUser(ctx, "Ada", "h1", "admin")
	require.NoError(t, err)
	assert.Equal(t, "ada", u.Username)
	_, err = s.CreateUser(ctx, "ADA", "h", "viewer")
	require.ErrorIs(t, err, metastore.ErrConflict)
	_, err = s.UserByName(ctx, "nobody")
	require.ErrorIs(t, err, metastore.ErrNotFound)

	tok := []byte("t1")
	require.NoError(t, s.CreateSession(ctx, u.ID, tok, time.Now().Add(time.Hour)))
	got, err := s.SessionUser(ctx, tok, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	assert.NotNil(t, got.LastLoginAt)
	_, err = s.SessionUser(ctx, tok, 0)
	require.ErrorIs(t, err, metastore.ErrNotFound, "idle session")
	require.NoError(t, s.CreateSession(ctx, u.ID, []byte("old"), time.Now().Add(-time.Hour)))
	_, err = s.SessionUser(ctx, []byte("old"), time.Hour)
	require.ErrorIs(t, err, metastore.ErrNotFound, "expired session")

	require.ErrorIs(t, s.UpdateUser(ctx, u.ID, "viewer", false), metastore.ErrLastAdmin)
	require.ErrorIs(t, s.UpdateUser(ctx, u.ID, "admin", true), metastore.ErrLastAdmin)
	_, err = s.CreateUser(ctx, "bob", "h2", "admin")
	require.NoError(t, err)
	require.NoError(t, s.UpdateUser(ctx, u.ID, "viewer", false))
	_, err = s.SessionUser(ctx, tok, time.Hour)
	require.ErrorIs(t, err, metastore.ErrNotFound, "a role change ends sessions")
	require.ErrorIs(t, s.UpdateUser(ctx, 999, "viewer", false), metastore.ErrNotFound)

	require.NoError(t, s.CreateSession(ctx, u.ID, tok, time.Now().Add(time.Hour)))
	require.NoError(t, s.SetPassword(ctx, u.ID, "h3"))
	_, err = s.SessionUser(ctx, tok, time.Hour)
	require.ErrorIs(t, err, metastore.ErrNotFound, "a password change ends sessions")
	require.ErrorIs(t, s.SetPassword(ctx, 999, "x"), metastore.ErrNotFound)
	require.NoError(t, s.DeleteSession(ctx, tok))
	us, err := s.Users(ctx)
	require.NoError(t, err)
	assert.Len(t, us, 2)
}

func TestAPIKeysAndAudit(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	k, err := s.CreateAPIKey(ctx, "grafana", "bgpx_ab", []byte("h"), "viewer", "ada", time.Now().Add(time.Hour))
	require.NoError(t, err)
	_, err = s.CreateAPIKey(ctx, "old", "bgpx_cd", []byte("e"), "viewer", "ada", time.Now().Add(-time.Hour))
	require.NoError(t, err)
	_, err = s.UseAPIKey(ctx, []byte("e"))
	require.ErrorIs(t, err, metastore.ErrNotFound)
	_, err = s.UseAPIKey(ctx, []byte("h"))
	require.NoError(t, err)
	ks, err := s.APIKeys(ctx)
	require.NoError(t, err)
	require.Len(t, ks, 2)
	assert.NotNil(t, ks[1].LastUsedAt)
	require.NoError(t, s.RevokeAPIKey(ctx, k.ID))
	require.ErrorIs(t, s.RevokeAPIKey(ctx, k.ID), metastore.ErrNotFound)
	_, err = s.UseAPIKey(ctx, []byte("h"))
	require.ErrorIs(t, err, metastore.ErrNotFound)

	require.NoError(t, s.Audit(ctx, "ada", "login", "", "10.0.0.1", nil))
	require.NoError(t, s.Audit(ctx, "ada", "vrf.save", "CUST-A", "10.0.0.1", map[string]any{"targets": 2}))
	log, err := s.AuditLog(ctx, 0, 10)
	require.NoError(t, err)
	require.Len(t, log, 2)
	assert.JSONEq(t, `{"targets":2}`, string(log[0].Detail))
	log, err = s.AuditLog(ctx, log[0].ID, 10)
	require.NoError(t, err)
	assert.Len(t, log, 1)
}

func TestVRFs(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	v, err := s.SaveVRF(ctx, &metastore.VRF{Name: "A", Customer: "Acme", Import: []string{"65000:2", "65000:1"}, Export: []string{"65000:1"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"65000:1", "65000:2"}, v.Import)
	v.Import, v.Description = nil, "x"
	v, err = s.SaveVRF(ctx, &v)
	require.NoError(t, err)
	assert.Empty(t, v.Import)
	assert.NotNil(t, v.Import)
	_, err = s.SaveVRF(ctx, &metastore.VRF{Name: "A"})
	require.ErrorIs(t, err, metastore.ErrConflict)
	_, err = s.SaveVRF(ctx, &metastore.VRF{ID: 999, Name: "Z"})
	require.ErrorIs(t, err, metastore.ErrNotFound)

	require.NoError(t, s.ImportVRFs(ctx, []metastore.VRF{
		{Name: "A", Import: []string{"65000:9"}}, {Name: "B", Import: []string{"65000:8"}, Export: []string{"65000:8"}}}))
	all, err := s.VRFs(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, v.ID, all[0].ID, "an import keeps the ID")
	assert.Equal(t, []string{"65000:9"}, all[0].Import)
	assert.Empty(t, all[0].Export)
	require.Error(t, s.ImportVRFs(ctx, []metastore.VRF{{Name: "C"}, {Name: "C"}}))
	require.NoError(t, s.DeleteVRF(ctx, v.ID))
	require.ErrorIs(t, s.DeleteVRF(ctx, v.ID), metastore.ErrNotFound)
}

func TestCollectorsAndPeers(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	old := time.Now().Add(-time.Hour)
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: old.UnixNano()}))
	require.NoError(t, s.CollectorSeen(ctx, "c1"))
	require.ErrorIs(t, s.CollectorSeen(ctx, "nope"), metastore.ErrNotFound)

	p := metastore.Peer{Collector: "c1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "r1", Address: "10.0.0.1",
		ASN: 4200000000, RIB: "adj-in-pre", Families: []string{"vpnv4"}, Since: old, SessionID: old.UnixNano()}
	require.NoError(t, s.PeerUp(ctx, &p))
	require.NoError(t, s.PeerUp(ctx, &p), "a replay changes nothing")
	unsynced, orphaned, err := s.Stale(ctx, time.Minute)
	require.NoError(t, err)
	assert.Len(t, unsynced, 1)
	assert.Empty(t, orphaned)
	require.NoError(t, s.PeerSynced(ctx, "c1", "p1", p.SessionID))
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: old.Add(30 * time.Minute).UnixNano()}))
	unsynced, orphaned, err = s.Stale(ctx, time.Minute)
	require.NoError(t, err)
	assert.Empty(t, unsynced)
	assert.Len(t, orphaned, 1, "the restarted collector did not bring it back")

	stale := p
	stale.SessionID--
	require.NoError(t, s.PeerDown(ctx, &stale, time.Now(), "old news"))
	ps, err := s.Peers(ctx)
	require.NoError(t, err)
	assert.True(t, ps[0].Up, "the end of an older session does not take down a newer one")
	require.NoError(t, s.PeerDown(ctx, &p, time.Now(), "hold timer"))
	ps, err = s.Peers(ctx)
	require.NoError(t, err)
	assert.False(t, ps[0].Up)
	assert.Equal(t, int64(1), ps[0].Flaps)
	ev, err := s.PeerEvents(ctx, old.Add(-time.Hour), 10)
	require.NoError(t, err)
	require.Len(t, ev, 3)
	assert.Equal(t, "hold timer", ev[0].Reason)

	require.NoError(t, s.CollectorOffline(ctx, "c1"))
	cs, err := s.Collectors(ctx)
	require.NoError(t, err)
	assert.False(t, cs[0].Connected)
	require.NoError(t, s.Prune(ctx, 0))
	require.NoError(t, s.DeleteCollector(ctx, "c1"))
	ps, err = s.Peers(ctx)
	require.NoError(t, err)
	assert.Empty(t, ps)
}

func TestAnomalies(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	a := metastore.Anomaly{Fingerprint: "f1", Kind: "flap", Severity: "warning", Title: "t", NLRI: "10.0.0.0/8", LastSeen: time.Now()}
	n, err := s.RecordAnomalies(ctx, nil)
	require.NoError(t, err)
	assert.Zero(t, n)
	n, err = s.RecordAnomalies(ctx, []metastore.Anomaly{a, a})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	a.Details = json.RawMessage(`{"x":1}`)
	n, err = s.RecordAnomalies(ctx, []metastore.Anomaly{a})
	require.NoError(t, err)
	assert.Zero(t, n)
	list := func(f metastore.AnomalyFilter) []metastore.Anomaly {
		f.Limit = 10
		out, err := s.Anomalies(ctx, f)
		require.NoError(t, err)
		return out
	}
	all := list(metastore.AnomalyFilter{Status: "open", Severity: "warning", Kind: "flap", NLRI: "10.0.0.0/8"})
	require.Len(t, all, 1)
	assert.Equal(t, int64(2), all[0].Occurrences)
	assert.JSONEq(t, `{"x":1}`, string(all[0].Details))
	c, err := s.OpenAnomalies(ctx)
	require.NoError(t, err)
	assert.Equal(t, []metastore.AnomalyCount{{Severity: "warning", Count: 1}}, c)

	up, err := s.UpdateAnomaly(ctx, all[0].ID, "acknowledged", "looking", "ada")
	require.NoError(t, err)
	assert.Equal(t, "ada", up.UpdatedBy)
	_, err = s.UpdateAnomaly(ctx, 999, "resolved", "", "ada")
	require.ErrorIs(t, err, metastore.ErrNotFound)
	_, err = s.RecordAnomalies(ctx, []metastore.Anomaly{a})
	require.NoError(t, err)
	assert.Equal(t, "acknowledged", list(metastore.AnomalyFilter{})[0].Status, "a recurrence does not reopen it")

	require.NoError(t, s.ResolveQuiet(ctx, []string{"flap"}, 0))
	n, err = s.RecordAnomalies(ctx, []metastore.Anomaly{a})
	require.NoError(t, err)
	assert.Equal(t, 1, n, "after resolution it is a new problem")
	assert.Len(t, list(metastore.AnomalyFilter{}), 2)
	assert.Len(t, list(metastore.AnomalyFilter{Before: list(metastore.AnomalyFilter{})[0].ID}), 1)
}

func TestLeadership(t *testing.T) {
	s := testdb.Meta(t)
	ctx, cancel := context.WithCancel(t.Context())
	leading := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- s.Lead(ctx, func(ctx context.Context) { close(leading); <-ctx.Done() })
	}()
	<-leading
	sctx, scancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer scancel()
	require.NoError(t, s.Lead(sctx, func(context.Context) { t.Error("two leaders at once") }))
	cancel()
	require.NoError(t, <-first)
	ran := false
	require.NoError(t, s.Lead(t.Context(), func(context.Context) { ran = true }))
	assert.True(t, ran)
}

func TestOpenErrors(t *testing.T) {
	_, err := metastore.Open(t.Context(), "postgres://u:hunter2@127.0.0.1:1/x?connect_timeout=1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "hunter2")
	_, err = metastore.Open(t.Context(), "postgres://%zz")
	require.Error(t, err)
	require.NoError(t, testdb.Meta(t).Ping(t.Context()))
}
