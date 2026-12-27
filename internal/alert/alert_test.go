package alert_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/jvoss/bgpexplorer/internal/alert"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

func box(t *testing.T) *alert.Box {
	t.Helper()
	b, err := alert.NewBox(strings.Repeat("k", 32))
	require.NoError(t, err)
	return b
}

func TestBox(t *testing.T) {
	b := box(t)
	sealed, err := b.Seal("a", &alert.Target{URL: "https://x/secret"})
	require.NoError(t, err)
	assert.False(t, bytes.Contains(sealed, []byte("secret")))
	got, err := b.Open("a", sealed)
	require.NoError(t, err)
	assert.Equal(t, "https://x/secret", got.URL)
	_, err = b.Open("b", sealed)
	require.Error(t, err, "bound to its name")
	_, err = alert.NewBox("short")
	require.Error(t, err)
	none, err := alert.NewBox("")
	require.NoError(t, err)
	_, err = none.Seal("a", &alert.Target{})
	require.ErrorIs(t, err, alert.ErrNoKey)
	_, err = none.Open("a", sealed)
	require.ErrorIs(t, err, alert.ErrNoKey)
}

func TestTargets(t *testing.T) {
	for _, u := range []string{"", "ftp://x", "https://", "https://u:p@x/", "::"} {
		_, err := (&alert.Target{URL: u}).Check(alert.Webhook)
		require.Error(t, err, u)
	}
	for _, x := range []string{"", "..", "a b", strings.Repeat("a", 250)} {
		_, err := (&alert.Target{Topic: x}).Check(alert.Kafka)
		require.Error(t, err, x)
	}
	s, err := (&alert.Target{URL: "https://hooks.example/T0KEN"}).Check(alert.Webhook)
	require.NoError(t, err)
	assert.Equal(t, "hooks.example", s)
}

// TestWebhookCannotReachInternalServices covers server-side request forgery.
func TestWebhookCannotReachInternalServices(t *testing.T) {
	hits := 0
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer inside.Close()
	closed, err := alert.NewSender(nil, alert.KafkaConfig{})
	require.NoError(t, err)
	for _, u := range []string{
		inside.URL, strings.Replace(inside.URL, "127.0.0.1", "localhost", 1), strings.Replace(inside.URL, "127.0.0.1", "[::ffff:127.0.0.1]", 1),
		"https://127.0.0.1/", "https://169.254.169.254/latest/meta-data", "https://10.0.0.1/", "https://[fd00::1]/", "https://[64:ff9b::7f00:1]/", "https://100.64.0.1/", "https://0.0.0.0/",
	} {
		err := closed.Send(t.Context(), alert.Webhook, &alert.Target{URL: u}, []alert.Event{{ID: "1"}})
		require.ErrorContains(t, err, "not allowed", u)
	}
	assert.Zero(t, hits)

	open, err := alert.NewSender(loopback, alert.KafkaConfig{})
	require.NoError(t, err)
	redirect := httptest.NewServer(http.RedirectHandler(inside.URL, http.StatusFound))
	defer redirect.Close()
	err = open.Send(t.Context(), alert.Webhook, &alert.Target{URL: redirect.URL}, []alert.Event{{}})
	require.ErrorContains(t, err, "status 302")
	assert.Zero(t, hits, "redirects are not followed")
	require.NoError(t, open.Send(t.Context(), alert.Webhook, &alert.Target{URL: inside.URL}, []alert.Event{{}}))
	assert.Equal(t, 1, hits)

	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	for u, want := range map[string]string{tlsSrv.URL: "certificate", "http://127.0.0.1:1/T0KEN": "could not connect", "http://no.invalid/T0KEN": "resolve"} {
		err := open.Send(t.Context(), alert.Webhook, &alert.Target{URL: u}, []alert.Event{{}})
		require.ErrorContains(t, err, want)
		assert.NotContains(t, err.Error(), "T0KEN")
	}
}

type lab struct {
	t      *testing.T
	routes *routestore.Store
	meta   *metastore.Store
	box    *alert.Box
	d      *alert.Dispatcher
	feed   *testdb.Feed
}

func newLab(t *testing.T, brokers ...string) *lab {
	t.Helper()
	l := &lab{t: t, routes: testdb.Routes(t), meta: testdb.Meta(t), box: box(t)}
	s, err := alert.NewSender(loopback, alert.KafkaConfig{Brokers: brokers})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	l.d = alert.NewDispatcher(l.routes, l.meta, l.box, s, prometheus.NewRegistry(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	l.feed = &testdb.Feed{T: t, Store: l.routes, Peer: &pb.Peer{Id: "p1", RouterName: "rr1", SessionId: 1}}
	return l
}

func (l *lab) destination(kind string, target *alert.Target) int64 {
	l.t.Helper()
	b, err := l.box.Seal(kind, target)
	require.NoError(l.t, err)
	d, err := l.meta.CreateAlertDestination(l.t.Context(), &metastore.AlertDestination{Name: kind, Kind: kind, Summary: "x", Config: b})
	require.NoError(l.t, err)
	return d.ID
}

func (l *lab) rule(name, source string, dest int64, s metastore.Selector) metastore.AlertRule {
	l.t.Helper()
	r, err := l.meta.SaveAlertRule(l.t.Context(), &metastore.AlertRule{Name: name, Enabled: true, Source: source, Selector: s, DestinationID: &dest, CreatedBy: "t"})
	require.NoError(l.t, err)
	return r
}

type hook struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	titles []string
	types  []string
	bodies [][]byte
	sigs   []string
}

func newHook(t *testing.T) *hook {
	t.Helper()
	h := &hook{status: 204}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		if h.status == 204 {
			var v struct{ Events []alert.Event }
			_ = json.Unmarshal(b, &v)
			for _, e := range v.Events {
				h.titles, h.types = append(h.titles, e.Title), append(h.types, e.Type)
			}
			h.bodies, h.sigs = append(h.bodies, b), append(h.sigs, r.Header.Get("X-Bgpx-Signature"))
		}
		w.WriteHeader(h.status)
	}))
	t.Cleanup(h.Close)
	return h
}

func TestRulesDeliverMatchingEventsOnce(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	h := newHook(t)
	dest := l.destination(alert.Webhook, &alert.Target{URL: h.URL, Secret: "s3cret", Format: alert.FormatJSON})

	peer := &metastore.Peer{Collector: "c1", ID: "p1", RouterName: "rr1", Families: []string{}, Since: time.Now(), SessionID: 1}
	require.NoError(t, l.meta.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	require.NoError(t, l.meta.PeerUp(ctx, peer))
	// What the routes come from. Its table has been complete for long.
	l.feed.Announce(time.Now(), "ipv4-unicast", "", "20.9.0.0/16") // Before the rules exist.
	require.NoError(t, l.meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, l.meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", Families: []string{}, Since: time.Now(), SessionID: 1}))
	require.NoError(t, l.meta.PeerSynced(ctx, "col-1", "p1", 1, time.Now().Add(-2*time.Hour)))

	l.rule("leaks", "anomaly", dest, metastore.Selector{MinSeverity: "warning", Events: []string{"open", "resolved"}})
	l.rule("sessions", "session", dest, metastore.Selector{Events: []string{"down"}, Routers: []string{"rr1"}})
	require.NoError(t, l.meta.ImportVRFs(ctx, []metastore.VRF{{Name: "RED", Import: []string{"65000:1"}}}))
	l.rule("red", "route", dest, metastore.Selector{Query: "vrf:RED", Routers: []string{"rr1"}})
	l.rule("with another router", "route", dest, metastore.Selector{Query: "vrf:RED", Routers: []string{"rr2"}})

	_, err := l.meta.RecordAnomalies(ctx, []metastore.Anomaly{
		{Fingerprint: "1", Kind: "route-leak", Severity: "critical", Title: "Big leak", LastSeen: time.Now()},
		{Fingerprint: "2", Kind: "x", Severity: "info", Title: "Boring", LastSeen: time.Now()},
	})
	require.NoError(t, err)
	as, err := l.meta.Anomalies(ctx, metastore.AnomalyFilter{Limit: 9})
	require.NoError(t, err)
	for _, a := range as {
		_, err = l.meta.UpdateAnomaly(ctx, a.ID, "resolved", "", "t")
		require.NoError(t, err)
	}
	require.NoError(t, l.meta.PeerDown(ctx, peer, time.Now(), "hold timer"))
	// Late: the collector held it back for an hour.
	l.feed.Announce(time.Now().Add(-time.Hour), "vpnv4", "65000:1", "10.0.0.0/24", testdb.Targets("65000:1"))
	l.feed.Announce(time.Now(), "vpnv4", "65000:2", "10.0.1.0/24", testdb.Targets("65000:2"))

	later := time.Now().Add(10 * time.Second)
	h.status = 503
	require.Eventually(t, func() bool { // Rows settle after two seconds.
		require.NoError(t, l.d.Run(ctx, later))
		rs, err := l.meta.AlertRules(ctx)
		require.NoError(t, err)
		return rs[0].Failures > 0 && rs[1].Failures > 0 && rs[2].Failures > 0
	}, 10*time.Second, 100*time.Millisecond)
	rs, err := l.meta.AlertRules(ctx)
	require.NoError(t, err)
	assert.Contains(t, rs[0].LastError, "status 503")
	require.NoError(t, l.d.Run(ctx, time.Now()), "failed rules wait")
	assert.Empty(t, h.titles)

	h.status = 204
	for range 3 {
		require.NoError(t, l.d.Run(ctx, time.Now().Add(time.Hour)))
	}
	assert.ElementsMatch(t, []string{"Big leak", "Resolved: Big leak", "Session with rr1 went down: hold timer",
		"rr1 announced 10.0.0.0/24 (RD 65000:1) via 192.0.2.1, AS path 65001 65002"}, h.titles)
	assert.ElementsMatch(t, []string{"anomaly.open", "anomaly.resolved", "session.down", "route.announce"}, h.types)
	ts := strings.TrimPrefix(strings.Split(h.sigs[0], ",")[0], "t=")
	sec, err := time.ParseDuration(ts + "s")
	require.NoError(t, err)
	assert.Equal(t, alert.Sign("s3cret", time.Unix(int64(sec.Seconds()), 0), h.bodies[0]), h.sigs[0])

	rs, err = l.meta.AlertRules(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(2), rs[0].Delivered)
	assert.Zero(t, rs[0].Failures)
	assert.Empty(t, rs[0].LastError)
	require.ErrorIs(t, l.meta.DeleteAlertDestination(ctx, dest), metastore.ErrInUse)
}

func TestKafka(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, "routes"))
	require.NoError(t, err)
	defer c.Close()
	l := newLab(t, c.ListenAddrs()...)
	ctx := t.Context()
	dest := l.destination(alert.Kafka, &alert.Target{Topic: "routes"})
	l.rule("all", "route", dest, metastore.Selector{Query: "within:20.0.0.0/8", Events: []string{"withdraw"}})
	for range 3 {
		l.feed.Announce(time.Now(), "ipv4-unicast", "", "20.0.0.0/16")
		l.feed.Withdraw(time.Now(), "ipv4-unicast", "", "20.0.0.0/16")
	}
	require.NoError(t, l.d.Run(ctx, time.Now().Add(10*time.Second)))
	ds, err := l.meta.AlertDestinations(ctx)
	require.NoError(t, err)

	k, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.ConsumeTopics("routes"), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	defer k.Close()
	var got []*kgo.Record
	for len(got) < 3 {
		f := k.PollFetches(ctx)
		require.NoError(t, f.Err())
		got = append(got, f.Records()...)
	}
	require.Len(t, got, 3)
	var e alert.Event
	require.NoError(t, json.Unmarshal(got[0].Value, &e))
	assert.Equal(t, "rr1 withdrew 20.0.0.0/16", e.Title)
	assert.Equal(t, got[0].Partition, got[2].Partition, "one route stays in order")

	bad, err := alert.NewSender(nil, alert.KafkaConfig{})
	require.NoError(t, err)
	require.ErrorIs(t, alert.Test(ctx, l.box, bad, &ds[0]), alert.ErrNoKafka)
	for _, m := range []string{"plain", "scram-sha-256", "scram-sha-512"} {
		s, err := alert.NewSender(nil, alert.KafkaConfig{Brokers: []string{"127.0.0.1:1"}, TLS: true, Username: "u", Password: "p", Mechanism: m})
		require.NoError(t, err)
		assert.True(t, s.HasKafka())
		s.Close()
	}
	_, err = alert.NewSender(nil, alert.KafkaConfig{Brokers: []string{"x"}, Username: "u", Mechanism: "md5"})
	assert.Error(t, err)
}

func TestSlack(t *testing.T) {
	h := newHook(t)
	s, err := alert.NewSender(loopback, alert.KafkaConfig{})
	require.NoError(t, err)
	events := make([]alert.Event, 25)
	events[0].Title = "<!channel> & co"
	require.NoError(t, s.Send(t.Context(), alert.Webhook, &alert.Target{URL: h.URL, Format: alert.FormatSlack}, events))
	var v struct{ Text string }
	require.NoError(t, json.Unmarshal(h.bodies[0], &v))
	assert.True(t, strings.HasPrefix(v.Text, "&lt;!channel&gt; &amp; co\n"))
	assert.Contains(t, v.Text, "and 5 more")
}

func TestCheckRule(t *testing.T) {
	vrf := func(string) (routestore.VRF, error) { return routestore.VRF{}, search.ErrUnknownVRF }
	ok := metastore.AlertRule{Source: "route", Selector: metastore.Selector{Query: "AS65000", Events: []string{"withdraw"}}}
	require.NoError(t, alert.CheckRule(&ok, search.Lookup{VRF: vrf}))
	for _, r := range []metastore.AlertRule{{Source: "x"}, {Source: "session", Selector: metastore.Selector{Events: []string{"open"}}}} {
		var e *alert.Error
		err := alert.CheckRule(&r, search.Lookup{VRF: vrf})
		require.ErrorAs(t, err, &e)
		assert.NotEmpty(t, e.Error())
	}
	assert.Error(t, alert.CheckRule(&metastore.AlertRule{Source: "route", Selector: metastore.Selector{Query: "vrf:X"}}, search.Lookup{VRF: vrf}))
}

func TestReceivers(t *testing.T) {
	type got struct {
		path, auth string
		body       map[string]any
		items      int
	}
	var all []got
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g := got{path: r.URL.Path, auth: r.Header.Get("Authorization")}
		b, _ := io.ReadAll(r.Body)
		if json.Unmarshal(b, &g.body) != nil { // Alertmanager takes a list.
			var l []map[string]any
			_ = json.Unmarshal(b, &l)
			g.body, g.items = l[0], len(l)
		}
		all = append(all, g)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	s, err := alert.NewSender(loopback, alert.KafkaConfig{})
	require.NoError(t, err)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	an := &metastore.Anomaly{Kind: "origin-change", NLRI: "11.0.0.0/8", Family: "ipv4-unicast", FirstSeen: at.Add(-time.Hour)}
	open := alert.Event{Type: "anomaly.open", Time: at, Title: "[x](http://evil) moved", Rule: "r", Status: alert.StatusFiring, Severity: "critical", About: "f1", Data: an}
	over := open
	over.Status = alert.StatusResolved
	send := func(format string) []got {
		t.Helper()
		all = nil
		target := &alert.Target{URL: srv.URL + "/base/", Format: format, Token: "tok"}
		_, err := target.Check(alert.Webhook)
		require.NoError(t, err)
		require.NoError(t, s.Send(t.Context(), alert.Webhook, target, []alert.Event{open, over}))
		return all
	}
	am := send(alert.FormatAlertmanager)
	require.Len(t, am, 1)
	assert.Equal(t, "/base/api/v2/alerts", am[0].path)
	assert.Equal(t, "Bearer tok", am[0].auth)
	assert.Equal(t, 2, am[0].items)
	an.Occurrences = 2
	assert.Equal(t, 6, send(alert.FormatAlertmanager)[0].items, "what it was before it got worse ends too")
	labels, _ := am[0].body["labels"].(map[string]any)
	assert.Equal(t, "origin-change", labels["alertname"])
	assert.Equal(t, "11.0.0.0/8", labels["prefix"])
	assert.NotContains(t, labels, "rd", "empty labels are left out")
	assert.Equal(t, "2026-01-02T02:04:05Z", am[0].body["startsAt"])
	assert.Equal(t, "2026-02-01T03:04:05Z", am[0].body["endsAt"], "stays until it is resolved")

	al := send(alert.FormatAlerta)
	require.Len(t, al, 2)
	assert.Equal(t, "/base/alert", al[0].path)
	assert.Equal(t, "Key tok", al[0].auth)
	assert.Equal(t, "critical", al[0].body["severity"])
	assert.Equal(t, "normal", al[1].body["severity"])
	assert.Equal(t, al[0].body["resource"], al[1].body["resource"])

	pd := send(alert.FormatPagerDuty)
	assert.Equal(t, "trigger", pd[0].body["event_action"])
	assert.Equal(t, "resolve", pd[1].body["event_action"])
	assert.Equal(t, pd[0].body["dedup_key"], pd[1].body["dedup_key"])
	assert.Equal(t, "tok", pd[0].body["routing_key"])
	assert.Empty(t, pd[0].auth)

	assert.Contains(t, fmt.Sprint(send(alert.FormatTeams)[0].body), `\[x\]`)
	assert.Contains(t, fmt.Sprint(send(alert.FormatDiscord)[0].body), "allowed_mentions:map[parse:[]]")
	_, err = (&alert.Target{Format: alert.FormatPagerDuty}).Check(alert.Webhook)
	require.Error(t, err)
	_, err = (&alert.Target{URL: "https://x", Format: "fax"}).Check(alert.Webhook)
	require.Error(t, err)
	host, err := (&alert.Target{Format: alert.FormatPagerDuty, Token: "k"}).Check(alert.Webhook)
	require.NoError(t, err)
	assert.Equal(t, "events.pagerduty.com", host)
}

// A rule without a destination shows its alerts on the page only.
func TestLog(t *testing.T) {
	l := newLab(t)
	_, err := l.meta.SaveAlertRule(t.Context(), &metastore.AlertRule{Name: "page", Enabled: true, Source: "anomaly", CreatedBy: "t"})
	require.NoError(t, err)
	_, err = l.meta.RecordAnomalies(t.Context(), []metastore.Anomaly{{Fingerprint: "monitor|7|x", Kind: "monitor", Severity: "critical", Title: "t", LastSeen: time.Now()}})
	require.NoError(t, err)
	var got []metastore.AlertLogEntry
	require.Eventually(t, func() bool {
		require.NoError(t, l.d.Run(t.Context(), time.Now()))
		got, err = l.meta.AlertLog(t.Context(), 0, 0, 10)
		require.NoError(t, err)
		return len(got) == 1
	}, 10*time.Second, 100*time.Millisecond)
	assert.Equal(t, "critical", got[0].Severity)
	assert.Equal(t, alert.StatusFiring, got[0].Status)
	assert.NotZero(t, got[0].AnomalyID)
	assert.Empty(t, got[0].Destination)

	// One cause at many routers is one line that can be opened.
	at := time.Now().Truncate(time.Minute).Add(30 * time.Second)
	many := []metastore.Anomaly{{Fingerprint: "monitor|8|x", Kind: "monitor", Severity: "critical", Title: "other", LastSeen: at}}
	for i := range 30 {
		many = append(many, metastore.Anomaly{Fingerprint: fmt.Sprintf("monitor|9|r%d", i), Kind: "monitor", Severity: "warning", Title: fmt.Sprintf("r%d", i), LastSeen: at})
	}
	_, err = l.meta.RecordAnomalies(t.Context(), many)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		require.NoError(t, l.d.Run(t.Context(), time.Now()))
		got, err = l.meta.AlertLog(t.Context(), 0, 0, 10)
		require.NoError(t, err)
		return len(got) == 3
	}, 10*time.Second, 100*time.Millisecond)
	i := slices.IndexFunc(got, func(e metastore.AlertLogEntry) bool { return e.Count == 30 })
	require.GreaterOrEqual(t, i, 0)
	all, err := l.meta.AlertsLike(t.Context(), got[i].ID, 100)
	require.NoError(t, err)
	assert.Len(t, all, 30)
	rest, err := l.meta.AlertLog(t.Context(), 0, got[0].ID, 10)
	require.NoError(t, err)
	assert.Len(t, rest, 2, "the next page goes on where the first ended")

	// A page can be cleared without losing what came since.
	page, other := got[0].RuleID, int64(999)
	n, err := l.meta.ClearAlerts(t.Context(), other, got[0].ID)
	require.NoError(t, err)
	assert.Zero(t, n)
	none, err := l.meta.AlertLog(t.Context(), other, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, none)
	require.NoError(t, l.meta.ClearAlertsLike(t.Context(), got[i].ID))
	require.ErrorIs(t, l.meta.ClearAlertsLike(t.Context(), got[i].ID), metastore.ErrNotFound)
	rest, err = l.meta.AlertLog(t.Context(), page, 0, 10)
	require.NoError(t, err)
	require.Len(t, rest, 2, "all 30 are gone")
	n, err = l.meta.ClearAlerts(t.Context(), page, rest[1].ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	require.NoError(t, l.meta.DeleteAlertRule(t.Context(), page, true))
	rest, err = l.meta.AlertLog(t.Context(), 0, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, rest)
}

// PagerDuty and the like keep an alert open until they hear of its end. A rule
// that no longer watches would never tell them.
func TestRulesThatStopCloseTheirAlerts(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	h := newHook(t)
	dest := l.destination(alert.Webhook, &alert.Target{URL: h.URL, Token: "k", Format: alert.FormatPagerDuty})
	require.NoError(t, l.meta.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	peer := &metastore.Peer{Collector: "c1", ID: "p1", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: time.Now(), SessionID: 1}
	require.NoError(t, l.meta.PeerUp(ctx, peer))
	paused := l.rule("paused", "anomaly", dest, metastore.Selector{})
	deleted := l.rule("deleted", "anomaly", dest, metastore.Selector{MinSeverity: "critical"})
	l.rule("sessions", "session", dest, metastore.Selector{Events: []string{"down"}})

	open := func() map[string]bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := map[string]bool{}
		for _, b := range h.bodies {
			var v struct {
				Action string `json:"event_action"`
				Key    string `json:"dedup_key"`
			}
			require.NoError(t, json.Unmarshal(b, &v))
			if v.Action == "trigger" {
				out[v.Key] = true
			} else {
				delete(out, v.Key)
			}
		}
		return out
	}
	until := func(want int, why string) {
		t.Helper()
		require.Eventually(t, func() bool {
			require.NoError(t, l.d.Run(ctx, time.Now()))
			return len(open()) == want
		}, 15*time.Second, 200*time.Millisecond, why)
	}
	report := func(fingerprint, severity string) {
		t.Helper()
		_, err := l.meta.RecordAnomalies(ctx, []metastore.Anomaly{{Fingerprint: fingerprint, Kind: "x", Severity: severity, Title: fingerprint, LastSeen: time.Now()}})
		require.NoError(t, err)
	}
	report("1", "critical")
	report("2", "warning")
	require.NoError(t, l.meta.PeerDown(ctx, peer, time.Now(), "gone"))
	until(4, "two of the first rule, one of the second, and the session")

	n, err := l.meta.RemovePeers(ctx, "rr1", "c1", "p1", "ann")
	require.NoError(t, err)
	require.Equal(t, 1, n)
	until(3, "nobody waits for a removed session")

	require.NoError(t, l.meta.DeleteAlertRule(ctx, deleted.ID, false))
	h.mu.Lock()
	h.status = 503
	h.mu.Unlock()
	require.NoError(t, l.d.Run(ctx, time.Now()), "one that does not answer is tried again")
	assert.Len(t, open(), 3)
	h.mu.Lock()
	h.status = 204
	h.mu.Unlock()
	_, err = l.meta.DelayClosing(ctx, dest, 0)
	require.NoError(t, err)
	until(2, "the rule is gone")

	paused.Enabled = false
	_, err = l.meta.SaveAlertRule(ctx, &paused)
	require.NoError(t, err)
	until(0, "the rule is paused")
	left, err := l.meta.AlertsToClose(ctx, 9)
	require.NoError(t, err)
	assert.Empty(t, left)

	// On again, it opens what is new, and that stays open.
	paused.Enabled = true
	_, err = l.meta.SaveAlertRule(ctx, &paused)
	require.NoError(t, err)
	report("3", "warning")
	until(1, "it watches again")
	require.NoError(t, l.d.Run(ctx, time.Now()))
	assert.Len(t, open(), 1)
}

// During maintenance nobody is bothered. What is still wrong afterwards counts.
func TestMaintenanceHoldsAlerts(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	h := newHook(t)
	dest := l.destination(alert.Webhook, &alert.Target{URL: h.URL, Secret: "s3cret", Format: alert.FormatJSON})
	require.NoError(t, l.meta.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	for i, at := range []string{"Berlin", "Paris"} {
		id := []string{"ber1", "par1"}[i]
		require.NoError(t, l.meta.PeerUp(ctx, &metastore.Peer{Collector: "c1", ID: id, RouterName: id, Router: "10.0.0." + strconv.Itoa(i+1), Location: at, Families: []string{}, Since: time.Now(), SessionID: 1}))
	}
	now := time.Now()
	work := metastore.Maintenance{Name: "Berlin", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour), Routers: []string{"10.0.0.1"}, Locations: []string{}, CreatedBy: "t"}
	work, err := l.meta.SaveMaintenance(ctx, &work)
	require.NoError(t, err)
	l.rule("all", "anomaly", dest, metastore.Selector{})
	l.rule("sessions", "session", dest, metastore.Selector{Events: []string{"down"}})
	_, err = l.meta.RecordAnomalies(ctx, []metastore.Anomaly{
		{Fingerprint: "1", Kind: "x", Severity: "warning", Title: "Berlin, short", LastSeen: now, Collector: "c1", PeerID: "ber1"},
		{Fingerprint: "2", Kind: "x", Severity: "warning", Title: "Berlin, lasting", LastSeen: now, Details: []byte(`{"routers":["ber1"]}`)},
		{Fingerprint: "3", Kind: "x", Severity: "warning", Title: "Paris", LastSeen: now, Collector: "c1", PeerID: "par1"},
	})
	require.NoError(t, err)
	for _, id := range []string{"ber1", "par1"} {
		require.NoError(t, l.meta.PeerDown(ctx, &metastore.Peer{Collector: "c1", ID: id, SessionID: 1}, now, "gone"))
	}
	sent := func(want int) []string {
		t.Helper()
		require.Eventually(t, func() bool {
			require.NoError(t, l.d.Run(ctx, time.Now()))
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.titles) >= want
		}, 15*time.Second, 200*time.Millisecond)
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.titles
	}
	assert.ElementsMatch(t, []string{"Paris", "Session with par1 went down: gone"}, sent(2))
	as, err := l.meta.Anomalies(ctx, metastore.AnomalyFilter{Limit: 9})
	require.NoError(t, err)
	for _, a := range as {
		if a.Title == "Berlin, short" {
			_, err = l.meta.UpdateAnomaly(ctx, a.ID, "resolved", "", "t")
			require.NoError(t, err)
		}
	}
	require.Eventually(t, func() bool { // Its end has been seen, and was not news.
		require.NoError(t, l.d.Run(ctx, time.Now()))
		rs, err := l.meta.AlertRules(ctx)
		require.NoError(t, err)
		held, err := l.meta.HeldAlerts(ctx, rs[0].ID, 9)
		require.NoError(t, err)
		return rs[0].CursorID >= 4 && len(held) == 1
	}, 15*time.Second, 200*time.Millisecond)
	assert.Len(t, sent(2), 2)
	require.NoError(t, l.meta.DeleteMaintenance(ctx, work.ID))
	assert.ElementsMatch(t, []string{"Berlin, lasting", "Session with ber1 did not come back after the maintenance"}, sent(4)[2:])
	require.NoError(t, l.d.Run(ctx, time.Now()))
	assert.Len(t, sent(4), 4, "once")
}

// An incident that somebody opened before the work ends when the session is
// back. One that nobody heard of does not.
func TestSessionsBackDuringMaintenance(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	h := newHook(t)
	l.rule("sessions", "session", l.destination(alert.Webhook, &alert.Target{URL: h.URL, Secret: "s3cret", Format: alert.FormatJSON}), metastore.Selector{})
	require.NoError(t, l.meta.CollectorOnline(ctx, &metastore.Collector{ID: "c1", BootID: 1}))
	peer := func(id string, session int64) *metastore.Peer {
		return &metastore.Peer{Collector: "c1", ID: id, RouterName: id, Router: "10.0.0.1", Families: []string{}, Since: time.Now(), SessionID: session}
	}
	titles := func() []string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.titles)
	}
	sent := func(want ...string) {
		t.Helper()
		require.Eventually(t, func() bool {
			require.NoError(t, l.d.Run(ctx, time.Now()))
			return len(titles()) >= len(want)
		}, 15*time.Second, 200*time.Millisecond)
		assert.ElementsMatch(t, want, titles())
	}
	require.NoError(t, l.meta.PeerUp(ctx, peer("a", 1)))
	require.NoError(t, l.meta.PeerUp(ctx, peer("b", 1)))
	require.NoError(t, l.meta.PeerDown(ctx, peer("a", 1), time.Now(), ""))
	seen := []string{"Session with a came up", "Session with b came up", "Session with a went down"}
	sent(seen...)
	work := metastore.Maintenance{Name: "all", StartsAt: time.Now().Add(-time.Minute), EndsAt: time.Now().Add(time.Hour), Routers: []string{}, Locations: []string{}, CreatedBy: "t"}
	_, err := l.meta.SaveMaintenance(ctx, &work)
	require.NoError(t, err)
	require.NoError(t, l.meta.PeerDown(ctx, peer("b", 1), time.Now(), ""))
	require.NoError(t, l.meta.PeerUp(ctx, peer("b", 2)))
	require.NoError(t, l.meta.PeerUp(ctx, peer("a", 2)))
	sent(append(seen, "Session with a came up")...)
}

func TestAlertmanagerFollowsSeverity(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	h := newHook(t)
	l.rule("bad", "anomaly", l.destination(alert.Webhook, &alert.Target{URL: h.URL, Secret: "s3cret", Format: alert.FormatJSON}), metastore.Selector{MinSeverity: "critical"})
	for _, s := range []string{"warning", "critical", "warning"} {
		_, err := l.meta.RecordAnomalies(ctx, []metastore.Anomaly{{Fingerprint: "1", Kind: "x", Severity: s, Title: "worse", LastSeen: time.Now()}})
		require.NoError(t, err)
	}
	require.Eventually(t, func() bool {
		require.NoError(t, l.d.Run(ctx, time.Now()))
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.titles) > 0
	}, 15*time.Second, 200*time.Millisecond, "told when it gets worse")
	as, err := l.meta.Anomalies(ctx, metastore.AnomalyFilter{Limit: 2})
	require.NoError(t, err)
	require.Len(t, as, 1)
	assert.Equal(t, "critical", as[0].Severity)
}
