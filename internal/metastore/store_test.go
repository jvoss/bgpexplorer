package metastore_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	require.NoError(t, s.SetPassword(ctx, u.ID, "h3", false))
	_, err = s.SessionUser(ctx, tok, time.Hour)
	require.ErrorIs(t, err, metastore.ErrNotFound, "a password change ends sessions")
	require.ErrorIs(t, s.SetPassword(ctx, 999, "x", false), metastore.ErrNotFound)
	require.NoError(t, s.DeleteSession(ctx, tok))
	us, _, err := s.People(ctx, nil, &metastore.PeopleFilter{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, us, 2)
}

func TestAPIKeysAndAudit(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	k, err := s.CreateAPIKey(ctx, &metastore.APIKey{Name: "grafana", Hint: "bgpx_ab", Role: "viewer", CreatedBy: "ada"}, []byte("h"))
	require.NoError(t, err)
	gone := time.Now().Add(-time.Hour)
	_, err = s.CreateAPIKey(ctx, &metastore.APIKey{Name: "old", Hint: "bgpx_cd", Role: "viewer", CreatedBy: "ada", ExpiresAt: &gone}, []byte("e"))
	require.NoError(t, err)
	_, err = s.UseAPIKey(ctx, []byte("e"))
	require.ErrorIs(t, err, metastore.ErrNotFound)
	_, err = s.UseAPIKey(ctx, []byte("h"))
	require.NoError(t, err)
	ks, err := s.APIKeys(ctx, "", "", 0, 10)
	require.NoError(t, err)
	require.Len(t, ks, 2)
	assert.NotNil(t, ks[1].LastUsedAt)
	for state, name := range map[string]string{"usable": "grafana", "ended": "old"} {
		ks, err = s.APIKeys(ctx, "", state, 0, 10)
		require.NoError(t, err)
		require.Len(t, ks, 1)
		assert.Equal(t, name, ks[0].Name)
	}
	require.NoError(t, s.RevokeAPIKey(ctx, k.ID))
	require.ErrorIs(t, s.RevokeAPIKey(ctx, k.ID), metastore.ErrNotFound)
	_, err = s.UseAPIKey(ctx, []byte("h"))
	require.ErrorIs(t, err, metastore.ErrNotFound)

	require.NoError(t, s.Audit(ctx, "ada", "login", "", "10.0.0.1", nil))
	require.NoError(t, s.Audit(ctx, "ada", "vrf.save", "CUST-A", "10.0.0.1", map[string]any{"targets": 2}))
	log, err := s.AuditLog(ctx, "", "", 0, 10)
	require.NoError(t, err)
	require.Len(t, log, 2)
	assert.JSONEq(t, `{"targets":2}`, string(log[0].Detail))
	log, err = s.AuditLog(ctx, "", "", log[0].ID, 10)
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

func TestImporters(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	in := func(rts ...string) []string { return rts }
	require.NoError(t, s.ImportVRFs(ctx, []metastore.VRF{
		{Name: "D", Import: in("1:1")}, {Name: "B", Customer: "Bee", Import: in("1:1")}, {Name: "A", Import: in("1:1", "1:0")}, {Name: "C", Import: in("1:1")},
		{Name: "E", Import: in("1:2")}, {Name: "OUT", Export: in("1:1")}}))
	b, err := s.VRFByName(ctx, "B")
	require.NoError(t, err)
	sets := [][]string{{"1:1", "1:0"}, {"1:2", "9:9"}, {}, {"1:1", "1:0"}, nil}
	type found struct {
		names []string
		count int
	}
	ask := func(among []int64) []found {
		is, err := s.Importers(ctx, sets, among, 3)
		require.NoError(t, err)
		require.Len(t, is, len(sets))
		out := make([]found, len(is))
		for i := range is {
			out[i] = found{[]string{}, is[i].Count}
			for _, v := range is[i].VRFs {
				out[i].names = append(out[i].names, v.Name)
			}
		}
		return out
	}
	none := found{[]string{}, 0}
	most := found{[]string{"A", "B", "C"}, 4}
	assert.Equal(t, []found{most, {[]string{"E"}, 1}, none, most, none}, ask(nil))
	one := found{[]string{"B"}, 1}
	assert.Equal(t, []found{one, none, none, one, none}, ask([]int64{b.ID}))
	assert.Equal(t, []found{none, none, none, none, none}, ask([]int64{}), "nobody's VRFs are not all VRFs")
	is, err := s.Importers(ctx, sets[:1], nil, 3)
	require.NoError(t, err)
	assert.Equal(t, metastore.Importer{ID: b.ID, Name: "B", Customer: "Bee", Target: "1:1"}, is[0].VRFs[1])
	assert.Equal(t, "1:0", is[0].VRFs[0].Target, "the first that matches")
	is, err = s.Importers(ctx, nil, nil, 3)
	require.NoError(t, err)
	assert.Empty(t, is)
}

func TestCollectorsAndPeers(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	old := time.Now().Add(-time.Hour)
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: old.UnixNano()}))
	require.NoError(t, s.CollectorSeen(ctx, "c1", ""))
	require.ErrorIs(t, s.CollectorSeen(ctx, "nope", ""), metastore.ErrNotFound)

	p := metastore.Peer{Collector: "c1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "r1", Address: "10.0.0.1",
		ASN: 4200000000, RIB: "adj-in-pre", Families: []string{"vpnv4"}, Since: old, SessionID: old.UnixNano()}
	require.NoError(t, s.PeerUp(ctx, &p))
	require.NoError(t, s.PeerUp(ctx, &p), "a replay changes nothing")
	unsynced, orphaned, err := s.Stale(ctx, 0)
	require.NoError(t, err)
	assert.Len(t, unsynced, 1)
	assert.Empty(t, orphaned)
	require.NoError(t, s.PeerSynced(ctx, "c1", "p1", p.SessionID, time.Now()))
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: old.Add(30 * time.Minute).UnixNano()}))
	unsynced, orphaned, err = s.Stale(ctx, 0)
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
	ev, err := s.PeerEvents(ctx, old.Add(-time.Hour), "", "", 0, 10)
	require.NoError(t, err)
	require.Len(t, ev, 3)
	assert.Equal(t, "hold timer", ev[0].Reason)

	require.NoError(t, s.CollectorOffline(ctx, "c1", ""))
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

// Thousands of people from an identity provider must stay easy to go through,
// and what the list says about them must be what they really may do.
func TestPeopleAndGroups(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	_, err := s.CreateUser(ctx, "root", "h", "admin")
	require.NoError(t, err)
	for i := range 120 {
		groups := []string{"staff", fmt.Sprintf("team-%d", i%3)}
		if i == 0 {
			groups = nil
		}
		_, err := s.SaveSSOUser(ctx, fmt.Sprint("idp ", i), fmt.Sprintf("p%03d", i), "viewer", groups)
		require.NoError(t, err)
	}
	rule := func(name, role string, enabled bool, groups ...string) metastore.AccessRule {
		r, err := s.SaveAccessRule(ctx, &metastore.AccessRule{Name: name, Enabled: enabled, Groups: groups, Role: role, Global: true, UpdatedBy: "t"})
		require.NoError(t, err)
		return r
	}
	limited := rule("team 1", "limited", true, "team-1")
	rule("team 1 later", "limited", true, "team-1")
	rule("off", "admin", false, "staff")
	rule("future", "operator", true, "not-seen-yet", "team-2")
	env := []metastore.GroupRole{{Role: "viewer", Groups: []string{"team-0", "team-2"}}}

	seen := []string{}
	f := metastore.PeopleFilter{Limit: 50}
	for {
		ps, total, err := s.People(ctx, env, &f)
		require.NoError(t, err)
		assert.Equal(t, 121, total)
		if len(ps) == 0 {
			break
		}
		for i := range ps {
			seen = append(seen, ps[i].Username)
		}
		f.After = seen[len(seen)-1]
	}
	assert.Len(t, seen, 121)
	count := func(f metastore.PeopleFilter) int {
		f.Limit = 1
		_, n, err := s.People(ctx, env, &f)
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, 1, count(metastore.PeopleFilter{Access: "none"}))
	assert.Equal(t, 40, count(metastore.PeopleFilter{Access: "limited"}))
	assert.Equal(t, 40, count(metastore.PeopleFilter{Access: "operator"}))
	assert.Equal(t, 39, count(metastore.PeopleFilter{Access: "viewer", Group: "staff"}))
	assert.Equal(t, 1, count(metastore.PeopleFilter{Kind: "local"}))
	assert.Equal(t, 10, count(metastore.PeopleFilter{Text: "P01"}))
	assert.Equal(t, 0, count(metastore.PeopleFilter{Text: "%"}), "wildcards are plain text")
	assert.Equal(t, 0, count(metastore.PeopleFilter{State: "disabled"}))
	assert.Equal(t, 0, count(metastore.PeopleFilter{IdleDays: 30}))
	ps, _, err := s.People(ctx, env, &metastore.PeopleFilter{Text: "p001", Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, limited.ID, ps[0].RuleID, "between limited rules the first counts")
	require.NoError(t, s.CreateSession(ctx, ps[0].ID, []byte("x"), time.Now().Add(time.Hour)))
	require.NoError(t, s.SignOut(ctx, ps[0].ID))
	_, err = s.SessionUser(ctx, []byte("x"), time.Hour)
	require.ErrorIs(t, err, metastore.ErrNotFound)

	gs, total, err := s.Groups(ctx, env, "", "", "", 10)
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	got := map[string]string{}
	for _, g := range gs {
		got[g.Name] = fmt.Sprintf("%d %s %s", g.People, g.Access, g.RuleName)
	}
	assert.Equal(t, map[string]string{"not-seen-yet": "0 operator future", "staff": "119 none ", "team-0": "39 viewer ", "team-1": "40 limited team 1", "team-2": "40 operator future"}, got)
	_, total, err = s.Groups(ctx, env, "TEAM", "limited", "", 10)
	require.NoError(t, err)
	assert.Equal(t, 1, total)

	// Unused accounts go, but not disabled ones, which would come back enabled.
	require.NoError(t, s.UpdateUser(ctx, ps[0].ID, "viewer", true))
	scripted, err := s.UserByName(ctx, "p002")
	require.NoError(t, err)
	_, err = s.CreateAPIKey(ctx, &metastore.APIKey{Name: "k", Hint: "h", Role: "viewer", UserID: &scripted.ID, CreatedBy: "p002"}, []byte("p"))
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, s.Forget(ctx, time.Millisecond, time.Millisecond))
	assert.Equal(t, 3, count(metastore.PeopleFilter{}), "who only uses the API stays as well")
}

func TestTheLatestStreamCounts(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	for _, stream := range []string{"old", "new"} {
		require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1, Stream: stream}))
	}
	require.ErrorIs(t, s.CollectorOffline(ctx, "c1", "old"), metastore.ErrNotFound)
	require.ErrorIs(t, s.CollectorSeen(ctx, "c1", "old"), metastore.ErrNotFound)
	cs, err := s.Collectors(ctx)
	require.NoError(t, err)
	assert.True(t, cs[0].Connected, "it came back before the end of the old stream was noticed")
	require.NoError(t, s.CollectorOffline(ctx, "c1", "new"))
}

func TestSweepQueue(t *testing.T) {
	s := testdb.Meta(t)
	ctx := t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	p := metastore.Peer{Collector: "c1", ID: "p", Families: []string{}, Since: time.Now(), SessionID: 1}
	queued := func() int {
		ws, err := s.Sweeps(ctx, 10)
		require.NoError(t, err)
		require.NoError(t, s.SweepsDone(ctx, ws))
		return len(ws)
	}
	require.NoError(t, s.PeerUp(ctx, &p))
	w := &metastore.Sweep{Collector: "c1", PeerID: "p", Family: "vpnv4", Before: 1, Seq: 5}
	require.NoError(t, s.QueueSweep(ctx, w, true))
	assert.Equal(t, 1, queued(), "nobody knows what was before the first session")
	require.NoError(t, s.PeerSynced(ctx, "c1", "p", 1, time.Now()))
	require.NoError(t, s.PeerDown(ctx, &p, time.Now(), ""))
	p.SessionID = 2
	require.NoError(t, s.PeerUp(ctx, &p))
	require.NoError(t, s.QueueSweep(ctx, w, true))
	ws, err := s.Sweeps(ctx, 10)
	require.NoError(t, err)
	require.Len(t, ws, 1, "what the last session had may not have come back")
	assert.True(t, ws[0].Gone())
	require.NotNil(t, ws[0].LostAt)
	assert.WithinDuration(t, time.Now(), *ws[0].LostAt, time.Minute)
	assert.Equal(t, 1, queued())
	p.SessionID = 3
	require.NoError(t, s.PeerUp(ctx, &p))
	require.NoError(t, s.QueueSweep(ctx, w, true))
	assert.Equal(t, 1, queued(), "the last session did not")
}

// Rules, monitors and planned work go on with a router that gets another name.
func TestNamesReachWhatIsSaved(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	for i, name := range []string{"10.0.0.1", "localhost", "localhost", "a", "b"} {
		ip := fmt.Sprintf("10.0.0.%d", i+1)
		require.NoError(t, s.PeerUp(ctx, &metastore.Peer{Collector: "c1", ID: ip, Source: "bgp", Router: ip, RouterName: name, Address: ip, Families: []string{}, Since: time.Now(), SessionID: 1}))
	}
	rule := func(name string, sel metastore.Selector) {
		_, err := s.SaveAlertRule(ctx, &metastore.AlertRule{Name: name, Enabled: true, Source: "session", Selector: sel, CreatedBy: "me"})
		require.NoError(t, err)
	}
	rule("1", metastore.Selector{Routers: []string{"10.0.0.1", "other"}})
	rule("2", metastore.Selector{Routers: []string{"localhost"}, Events: []string{"down"}})
	rule("3", metastore.Selector{Routers: []string{"a"}})
	rule("4", metastore.Selector{Query: `origin:1  Router:"10.0.0.1" within:10.0.0.1/32`})
	rule("5", metastore.Selector{Query: "router:localhost"})
	_, err := s.SaveMonitor(ctx, &metastore.Monitor{Name: "m", Enabled: true, Kind: "expect", Severity: "info", Config: metastore.MonitorConfig{Query: "router:a", Must: "router:b"}, UpdatedBy: "me"})
	require.NoError(t, err)
	_, err = s.SaveMaintenance(ctx, &metastore.Maintenance{Name: "w", StartsAt: time.Now(), EndsAt: time.Now().Add(time.Hour), Routers: []string{"localhost", "a", "10.0.0.1"}, Locations: []string{}, CreatedBy: "me"})
	require.NoError(t, err)

	require.NoError(t, s.NameRouters(ctx, []metastore.RouterName{{Router: "10.0.0.1", Name: "fra edge1"}, {Router: "10.0.0.2", Name: "ber"}, {Router: "10.0.0.4", Name: "b"}, {Router: "10.0.0.5", Name: "a"}}))
	rs, err := s.AlertRules(ctx)
	require.NoError(t, err)
	got := map[string]metastore.Selector{}
	for _, r := range rs {
		got[r.Name] = r.Selector
	}
	assert.Equal(t, []string{"fra edge1", "other"}, got["1"].Routers)
	assert.Equal(t, []string{"localhost", "ber"}, got["2"].Routers, "another router still has the old name")
	assert.Equal(t, []string{"down"}, got["2"].Events)
	assert.Equal(t, []string{"b"}, got["3"].Routers, "two that trade names are told apart")
	assert.Equal(t, `origin:1  Router:"fra edge1" within:10.0.0.1/32`, got["4"].Query)
	assert.Equal(t, "router:localhost", got["5"].Query, "a search names one router only")
	ms, err := s.Monitors(ctx)
	require.NoError(t, err)
	assert.Equal(t, "router:b", ms[0].Config.Query)
	assert.Equal(t, "router:a", ms[0].Config.Must)
	ws, err := s.Maintenance(ctx, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"localhost", "ber", "b", "10.0.0.1"}, ws[0].Routers, "an address stays one")
}

// Another session makes up for a lost one only if it shows the same: the same
// table of the same VRF.
func TestWhatALostSessionCosts(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	at := time.Now().Add(-time.Hour)
	for _, c := range []string{"c1", "c2"} {
		require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: c, BootID: 1}))
	}
	peer := func(c, id, rd string) *metastore.Peer {
		p := &metastore.Peer{Collector: c, ID: id, Source: "bmp", Router: "10.0.0.1", RouterName: "r1", Address: "10.0.0.1", RIB: "loc-rib", VRFRD: rd, Families: []string{}, Since: at, SessionID: 1}
		require.NoError(t, s.PeerUp(ctx, p))
		return p
	}
	peer("c1", "red", "0:5")
	blue := peer("c1", "blue", "0:7")
	require.NoError(t, s.PeerDown(ctx, blue, time.Now(), "gone"))
	rs, err := s.Routers(ctx)
	require.NoError(t, err)
	assert.Equal(t, []int{2, 1, 1}, []int{rs[0].Sessions, rs[0].Down, rs[0].Lost}, "the table of another VRF is no substitute")

	peer("c2", "blue", "0:7")
	rs, err = s.Routers(ctx)
	require.NoError(t, err)
	assert.Equal(t, []int{3, 1, 0}, []int{rs[0].Sessions, rs[0].Down, rs[0].Lost}, "the other collector still sees it")
}

// Until the whole table is here, its size says little. Another collector that has
// all of it makes up for that.
func TestTablesThatStillArrive(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	at := time.Now()
	for _, c := range []string{"c1", "c2"} {
		require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: c, BootID: 1}))
	}
	up := func(c, id string) {
		require.NoError(t, s.PeerUp(ctx, &metastore.Peer{Collector: c, ID: id, Source: "bmp", Router: "10.0.0.1", RouterName: "r1", Address: id, RIB: "loc-rib", Families: []string{}, Since: at, SessionID: 1}))
	}
	arriving := func() int {
		rs, err := s.Routers(ctx)
		require.NoError(t, err)
		return rs[0].Arriving
	}
	up("c1", "10.0.0.1")
	up("c1", "10.0.0.2")
	assert.Equal(t, 2, arriving())
	require.NoError(t, s.PeerSynced(ctx, "c1", "10.0.0.1", 1, at))
	assert.Equal(t, 1, arriving())
	up("c2", "10.0.0.2")
	require.NoError(t, s.PeerSynced(ctx, "c2", "10.0.0.2", 1, at))
	assert.Equal(t, 0, arriving(), "the other collector has it")
	up("c2", "10.0.0.1")
	assert.Equal(t, 0, arriving())
	require.NoError(t, s.PeerDown(ctx, &metastore.Peer{Collector: "c1", ID: "10.0.0.1", SessionID: 1}, at, "gone"))
	assert.Equal(t, 1, arriving(), "a session that is down has nothing to offer")
}

// Whoever changes a router can say that a session is gone for good.
func TestRemovedSessions(t *testing.T) {
	s, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, s.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	p := map[string]*metastore.Peer{}
	for _, id := range []string{"up", "old", "older", "busy"} {
		p[id] = &metastore.Peer{Collector: "c1", ID: id, Source: "bmp", Router: "10.0.0.1", RouterName: "r1", Address: id, Families: []string{}, Since: time.Now(), SessionID: 1}
		require.NoError(t, s.PeerUp(ctx, p[id]))
	}
	for _, id := range []string{"old", "older", "busy"} {
		require.NoError(t, s.PeerDown(ctx, p[id], time.Now(), "gone"))
	}
	busy := metastore.Sweep{Collector: "c1", PeerID: "busy", Before: 2, Seq: 1}
	require.NoError(t, s.QueueSweep(ctx, &busy, false))
	_, err := s.RecordAnomalies(ctx, []metastore.Anomaly{
		{Fingerprint: "a", Kind: "session-down", Severity: "critical", Title: "old", Collector: "c1", PeerID: "old", LastSeen: time.Now()},
		{Fingerprint: "b", Kind: "session-down", Severity: "critical", Title: "older", Collector: "c1", PeerID: "older", LastSeen: time.Now()},
	})
	require.NoError(t, err)
	remove := func(router, id string) int {
		t.Helper()
		n, err := s.RemovePeers(ctx, router, "c1", id, "ann")
		require.NoError(t, err)
		return n
	}
	left := func() (ids []string) {
		t.Helper()
		ps, err := s.PeersOf(ctx, "r1")
		require.NoError(t, err)
		for i := range ps {
			ids = append(ids, ps[i].ID)
		}
		return ids
	}
	assert.Zero(t, remove("r1", "up"), "it works")
	assert.Zero(t, remove("r2", "old"), "of another router")
	assert.Equal(t, 1, remove("r1", "old"))
	assert.ElementsMatch(t, []string{"up", "older", "busy"}, left())
	open, err := s.Anomalies(ctx, metastore.AnomalyFilter{Status: "open", Limit: 9})
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, "older", open[0].Title)

	assert.Equal(t, 1, remove("r1", ""), "all but the one whose routes are still being withdrawn")
	assert.ElementsMatch(t, []string{"up", "busy"}, left())
	require.NoError(t, s.SweepsDone(ctx, []metastore.Sweep{busy}))
	assert.Equal(t, 1, remove("r1", ""))

	p["old"].SessionID = 2
	require.NoError(t, s.PeerUp(ctx, p["old"]))
	assert.ElementsMatch(t, []string{"up", "old"}, left(), "the router reports it again")
}
