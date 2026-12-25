package monitor_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/monitor"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
	"github.com/jvoss/bgpexplorer/internal/sources"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

const v4 = "ipv4-unicast"

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type config = metastore.MonitorConfig

type lab struct {
	*testdb.Feed
	t    *testing.T
	meta *metastore.Store
	r    *monitor.Runner
}

func newLab(t *testing.T, all ...sources.Source) *lab {
	t.Helper()
	peer := &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1", Asn: 65000, Rib: "adj-in-pre", SessionId: 1}
	l := &lab{t: t, Feed: &testdb.Feed{T: t, Store: testdb.Routes(t), Peer: peer}, meta: testdb.Meta(t)}
	l.r = monitor.New(l.Store, l.meta, sources.NewSet(all, l.meta, prometheus.NewRegistry()), quiet)
	return l
}

func (l *lab) add(name, kind string, c config) metastore.Monitor {
	l.t.Helper()
	m := &metastore.Monitor{Name: name, Enabled: true, Kind: kind, Severity: "warning", Config: c, UpdatedBy: "t"}
	require.NoError(l.t, monitor.Check(m, search.Catalog(l.t.Context(), l.meta)))
	saved, err := l.meta.SaveMonitor(l.t.Context(), m)
	require.NoError(l.t, err)
	return saved
}

// run checks once and returns the titles of what is open.
func (l *lab) run(at time.Time) []string {
	l.t.Helper()
	require.NoError(l.t, l.r.Run(l.t.Context(), at))
	return l.open()
}

func (l *lab) open() []string {
	l.t.Helper()
	as, err := l.meta.Anomalies(l.t.Context(), metastore.AnomalyFilter{Status: "open", Kind: monitor.Kind, Limit: 100})
	require.NoError(l.t, err)
	out := []string{}
	for i := range as {
		out = append(out, as[i].Title)
	}
	return out
}

func f(v float64) *float64 { return &v }

func TestThresholds(t *testing.T) {
	l := newLab(t)
	now := time.Now()
	path := testdb.Path("100 200", 100, 200)
	for _, p := range []string{"11.0.0.0/24", "11.0.1.0/24", "11.0.2.0/24", "11.0.3.0/24"} {
		l.Announce(now.Add(-2*time.Hour), v4, "", p, path)
	}
	l.add("low", monitor.Threshold, config{Metric: "routes", Per: "router", Below: f(3)})
	l.add("drop", monitor.Threshold, config{Metric: "destinations", Per: "all", DropsPercent: 50, Window: 10})
	l.add("patient", monitor.Threshold, config{Metric: "routes", Per: "router", Below: f(3), For: 5})
	assert.Empty(t, l.run(now.Add(-10*time.Minute)))
	for _, p := range []string{"11.0.0.0/24", "11.0.1.0/24", "11.0.2.0/24"} {
		l.Withdraw(now.Add(-time.Minute), v4, "", p)
	}
	assert.ElementsMatch(t, []string{"low: rr1 has 1 routes, below 3", "drop: 1 destinations, down 75% from 4 10 minutes ago"}, l.run(now))
	l.Withdraw(now, v4, "", "11.0.3.0/24")
	assert.Contains(t, l.run(now.Add(6*time.Minute)), "patient: rr1 has 0 routes, below 3", "a router without any route still counts")
	l.Announce(now.Add(time.Second), v4, "", "11.0.0.0/24", path)
	l.Announce(now.Add(time.Second), v4, "", "11.0.1.0/24", path)
	l.Announce(now.Add(time.Second), v4, "", "11.0.2.0/24", path)
	assert.Empty(t, l.run(now.Add(20*time.Minute)), "resolves once it is over")
	vs, err := l.Store.MonitorValues(t.Context(), 1, "", now.Add(-time.Hour), now.Add(time.Hour), 100)
	require.NoError(t, err)
	assert.Len(t, vs, 4)
	for _, m := range []string{"routers", "origins", "as_paths", "next_hops", "path_length", "updates"} {
		for _, per := range []string{"all", "router", "peer", "rd"} {
			f, err := search.Parse("", search.Lookup{})
			require.NoError(t, err)
			got, err := l.Store.Measure(t.Context(), f, routestore.Metric(m), per, now.Add(2*time.Second))
			require.NoError(t, err, m+per)
			assert.Len(t, got, 1, m+per)
		}
	}
}

func TestChanges(t *testing.T) {
	l := newLab(t)
	now := time.Now().Add(-10 * time.Minute)
	l.Announce(now.Add(-time.Hour), v4, "", "11.0.0.0/24", testdb.Path("100 200", 100, 200))
	l.Announce(now.Add(-time.Hour), v4, "", "11.0.1.0/24", testdb.Path("100 200", 100, 200))
	l.Announce(now.Add(-time.Hour), v4, "", "12.0.0.0/24", testdb.Path("100 200", 100, 200))
	m := l.add("mine", monitor.Change, config{Query: "within:11.0.0.0/16", Attributes: []string{"as_path", "communities", "presence"}})
	assert.Empty(t, l.run(now), "watching starts now")
	l.Announce(now.Add(time.Minute), v4, "", "11.0.0.0/24", testdb.Path("300 200", 300, 200))
	l.Announce(now.Add(time.Minute), v4, "", "12.0.0.0/24", testdb.Path("300 200", 300, 200))
	l.Withdraw(now.Add(time.Minute), v4, "", "11.0.1.0/24")
	assert.ElementsMatch(t, []string{"mine: AS path of 11.0.0.0/24 changed from 100 200 to 300 200 on 1 router", "mine: 11.0.1.0/24 disappeared on 1 router"}, l.run(now.Add(2*time.Minute)))
	assert.Len(t, l.run(now.Add(3*time.Minute)), 2, "a change stays open for a while")
	list, err := l.meta.Monitors(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 2, list[0].Open)
	assert.Empty(t, list[0].LastError)
	assert.NotNil(t, list[0].LastRun)
	require.NoError(t, l.meta.DeleteMonitor(t.Context(), m.ID, "t"))
	assert.Empty(t, l.open())
	require.ErrorIs(t, l.meta.DeleteMonitor(t.Context(), m.ID, "t"), metastore.ErrNotFound)
}

func TestExpectations(t *testing.T) {
	l := newLab(t)
	now := time.Now()
	l.Announce(now, v4, "", "11.0.0.0/24", testdb.Path("100 200", 100, 200))
	l.Announce(now, v4, "", "11.0.1.0/24", testdb.Path("100 666", 100, 666))
	m := l.add("ours", monitor.Expect, config{Query: "within:11.0.0.0/16", Must: "origin:200"})
	assert.Equal(t, []string{"ours: 11.0.1.0/24 does not match origin:200 on 1 router"}, l.run(now))
	m.Config.Must = "vrf:gone"
	_, err := l.meta.SaveMonitor(t.Context(), &m)
	require.NoError(t, err)
	assert.Empty(t, l.run(now), "an edit closes what the old version found")
	got, err := l.meta.Monitor(t.Context(), m.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, got.LastError)
}

type outside struct {
	x    sources.PublicPrefix
	feed chan sources.PublicUpdate
}

func (*outside) Info() sources.SourceInfo { return sources.SourceInfo{Name: "fake", Title: "Fake"} }

func (o *outside) LookupPrefix(context.Context, netip.Prefix) (*sources.PublicPrefix, error) {
	return &o.x, nil
}

func (o *outside) Follow(ctx context.Context, _ []netip.Prefix, tell func(sources.PublicUpdate)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case u := <-o.feed:
			tell(u)
		}
	}
}

func TestPublicPrefixes(t *testing.T) {
	mine := netip.MustParsePrefix("11.0.0.0/16")
	o := &outside{feed: make(chan sources.PublicUpdate), x: sources.PublicPrefix{Prefix: mine, Routing: true, Seeing: 50, Total: 100, Origins: []sources.PublicOrigin{{ASN: 200}, {ASN: 666}},
		MoreSpecific: []sources.PublicOrigin{{ASN: 667, Prefix: netip.MustParsePrefix("11.0.9.0/24")}}, Paths: []sources.PublicPath{{ASPath: "1 100 200 200"}, {ASPath: "1 999 200"}}}}
	l := newLab(t, o)
	l.add("public", monitor.Public, config{Prefixes: []netip.Prefix{mine}, Origins: []uint32{200}, Upstreams: []uint32{100}, MinVisibility: 90})
	assert.Empty(t, l.run(time.Now()))
	ms, err := l.meta.Monitors(t.Context())
	require.NoError(t, err)
	assert.Contains(t, ms[0].LastError, "No outside source")

	require.NoError(t, l.meta.SetLookupPolicy(t.Context(), &metastore.LookupPolicy{Enabled: []string{"fake"}}, "t"))
	assert.ElementsMatch(t, []string{
		"public: AS666 announces 11.0.0.0/16, seen by Fake", "public: AS667 announces 11.0.9.0/24 inside 11.0.0.0/16, seen by Fake",
		"public: 11.0.0.0/16 leaves through AS999, seen by Fake", "public: only 50% of Fake vantage points see 11.0.0.0/16",
	}, l.run(time.Now().Add(10*time.Minute)))

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); l.r.Follow(ctx) }()
	hijack := sources.PublicUpdate{Time: time.Now(), Prefix: netip.MustParsePrefix("11.0.5.0/24"), Collector: "rrc00", Peer: "5.5.5.5", PeerAS: 5, Path: []uint32{5, 668}}
	o.feed <- hijack
	assert.Eventually(t, func() bool {
		return slices.Contains(l.open(), "public: AS668 announces 11.0.5.0/24, seen by 1 vantage point")
	}, 10*time.Second, 50*time.Millisecond, "within seconds")
	us, err := l.Store.OutsideUpdates(t.Context(), []netip.Prefix{mine}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), 10)
	require.NoError(t, err)
	require.Len(t, us, 1)
	assert.Equal(t, hijack.Prefix, us[0].Prefix)
	assert.Equal(t, hijack.Path, us[0].Path)

	for i := range 11 { // More than the tenth that may miss it.
		o.feed <- sources.PublicUpdate{Time: time.Now(), Prefix: mine, Withdrawn: true, Collector: "rrc00", Peer: string(rune('a' + i))}
	}
	hijack.Path = []uint32{5, 100, 200}
	o.feed <- hijack
	assert.Eventually(t, func() bool { return slices.Contains(l.open(), "public: 11 vantage points lost 11.0.0.0/16") }, 10*time.Second, 50*time.Millisecond)
	assert.NotContains(t, l.run(time.Now().Add(20*time.Minute)), "public: AS668 announces 11.0.5.0/24, seen by 1 vantage point", "over once the right route is back")
	cancel()
	<-done
}

func TestCheck(t *testing.T) {
	p := []netip.Prefix{netip.MustParsePrefix("11.0.0.0/16")}
	for name, m := range map[string]metastore.Monitor{
		"no kind":           {},
		"no metric":         {Kind: monitor.Threshold},
		"no limit":          {Kind: monitor.Threshold, Config: config{Metric: "routes", Per: "all"}},
		"impossible limits": {Kind: monitor.Threshold, Config: config{Metric: "routes", Per: "all", Below: f(9), Above: f(1)}},
		"no window":         {Kind: monitor.Threshold, Config: config{Metric: "routes", Per: "all", DropsPercent: 5}},
		"bad query":         {Kind: monitor.Threshold, Config: config{Query: "within:x", Metric: "routes", Per: "all", Below: f(1)}},
		"whole table":       {Kind: monitor.Change, Config: config{Attributes: []string{"med"}}},
		"no attribute":      {Kind: monitor.Change, Config: config{Query: "AS1"}},
		"unknown attribute": {Kind: monitor.Change, Config: config{Query: "AS1", Attributes: []string{"x"}}},
		"no expectation":    {Kind: monitor.Expect, Config: config{Query: "AS1"}},
		"bad expectation":   {Kind: monitor.Expect, Config: config{Query: "AS1", Must: "within:x"}},
		"no prefix":         {Kind: monitor.Public},
		"nothing to check":  {Kind: monitor.Public, Config: config{Prefixes: p}},
	} {
		require.Error(t, monitor.Check(&m, search.Lookup{}), name)
	}
}
