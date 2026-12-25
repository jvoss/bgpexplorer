package alert_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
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
	r, err := l.meta.SaveAlertRule(l.t.Context(), &metastore.AlertRule{Name: name, Enabled: true, Source: source, Selector: s, DestinationID: dest, CreatedBy: "t"})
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
	l.feed.Announce(time.Now(), "ipv4-unicast", "", "20.9.0.0/16") // Before the rules exist.

	l.rule("leaks", "anomaly", dest, metastore.Selector{MinSeverity: "warning", Events: []string{"open", "resolved"}})
	l.rule("sessions", "session", dest, metastore.Selector{Events: []string{"down"}, Routers: []string{"rr1"}})
	require.NoError(t, l.meta.ImportVRFs(ctx, []metastore.VRF{{Name: "RED", Import: []string{"65000:1"}}}))
	l.rule("red", "route", dest, metastore.Selector{Query: "vrf:RED"})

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
	vrf := func(string) ([]string, error) { return nil, search.ErrUnknownVRF }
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
