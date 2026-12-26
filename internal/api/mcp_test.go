package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// fleet gives two routers that differ about 20.0.0.0/8.
func (e *env) fleet() {
	now := time.Now()
	require.NoError(e.t, e.rpki.Load(strings.NewReader(`{"roas":[{"asn":65002,"prefix":"20.0.0.0/8","maxLength":16,"ta":"ripe"}]}`)))
	require.NoError(e.t, e.meta.CollectorOnline(e.t.Context(), &metastore.Collector{ID: "col-1"}))
	for i, n := range []string{"rr1", "rr2"} {
		addr := []string{"10.0.0.1", "10.0.0.2"}[i]
		e.feed.Peer = &pb.Peer{Id: n, Source: "bmp", Router: addr, RouterName: n, Address: addr, Asn: 65000, SessionId: 1, Rib: "loc-rib"}
		require.NoError(e.t, e.meta.PeerUp(e.t.Context(), &metastore.Peer{Collector: "col-1", ID: n, Source: "bmp", Router: addr, RouterName: n, Address: addr, ASN: 65000, RIB: "loc-rib", Families: []string{v4}, Since: now, SessionID: 1}))
	}
	e.feed.Announce(now.Add(-time.Hour), v4, "", "20.0.0.0/8", testdb.Path("65003 65001 65002", 65003, 65001, 65002))
	e.feed.Announce(now.Add(-time.Minute), v4, "", "20.0.0.0/8", testdb.Path("65003 65009", 65003, 65009))
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (e *env) agent(key string) (*mcp.ClientSession, error) {
	srv := httptest.NewServer(e.h)
	e.t.Cleanup(srv.Close)
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	return c.Connect(e.t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer(key)}}, nil)
}

func TestAgents(t *testing.T) {
	e := setup(t)
	e.fleet()
	_, err := e.agent("bgpx_wrong")
	require.Error(t, err, "a wrong key is refused at once")
	_, err = e.agent("")
	require.Error(t, err, "nothing is open to guests")

	s, err := e.agent(e.keys[auth.Viewer])
	require.NoError(t, err)
	defer func() { _ = s.Close() }()
	tools, err := s.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 12)
	for _, x := range tools.Tools {
		assert.True(t, x.Annotations.ReadOnlyHint, x.Name)
		assert.NotEmpty(t, x.Description)
	}
	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err, name)
		require.Len(t, r.Content, 1, name)
		c, ok := r.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		return c.Text, r.IsError
	}
	since := time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	for _, c := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"lookup_route", map[string]any{"address": "20.1.2.3"}, []string{`"headline":"`, "did not authorize", `"routers_compared":2`, `"link":"https://127.0.0.1:`, "/reach?address=20.1.2.3"}},
		{"explain_router", map[string]any{"address": "20.1.2.3", "router": "rr2"}, []string{`"router":"rr2"`, `"as_path":"65003 65009"`, `"used":true`}},
		{"compare_routers", map[string]any{"address": "20.1.2.3", "router": "rr1", "with": "rr2"}, []string{"rr1 has no route"}},
		{"search_routes", map[string]any{"query": "within:20.0.0.0/8", "limit": 5000}, []string{`"nlri":"20.0.0.0/8"`}},
		{"route_history", map[string]any{"query": "20.0.0.0/8"}, []string{`"as_path":"65003 65001 65002"`}},
		{"compare_times", map[string]any{"from": since}, []string{`"old_as_path":"65003 65001 65002"`}},
		{"list_anomalies", map[string]any{"before": 5}, []string{`"anomalies":[]`}},
		{"list_routers", map[string]any{"name": "RR1"}, []string{`"matching":1`, `"name":"rr1"`}},
		{"what_if", map[string]any{"asn": 65003}, []string{`"lost":1`}},
		{"find_vrfs", nil, []string{`"items":[]`}},
		{"public_view", map[string]any{"resource": "20.0.0.0/8"}, []string{`"sources":[`}},
		{"overview", nil, []string{`"peers_up":2`}},
	} {
		text, failed := call(c.tool, c.args)
		assert.False(t, failed, "%s: %s", c.tool, text)
		assert.True(t, json.Valid([]byte(text)), c.tool)
		for _, w := range c.want {
			assert.Contains(t, text, w, c.tool)
		}
	}
	for tool, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"lookup_route":    {map[string]any{"address": "nonsense"}, "not an IP address"},
		"explain_router":  {map[string]any{"address": "20.1.2.3", "router": "x"}, "No router has this name"},
		"compare_routers": {map[string]any{"address": "20.1.2.3", "router": "rr1", "with": "rr1"}, "Name two different routers"},
		"search_routes":   {map[string]any{"query": "x", "at": "yesterday"}, "at"},
		"what_if":         {nil, "Name either a router"},
	} {
		text, failed := call(tool, c.args)
		assert.True(t, failed, tool)
		assert.Contains(t, text, c.want)
	}
	w := e.do(&req{method: "GET", path: "/llms.txt"})
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "/mcp")
}

// TestAgentsOfGuests: what a rule leaves out stays hidden behind the tools too.
func TestAgentsOfGuests(t *testing.T) {
	e := setup(t)
	e.fleet()
	_, err := e.meta.SaveAccessRule(t.Context(), &metastore.AccessRule{Name: "Public", Enabled: true, Guests: true, Role: "limited", Global: true, Ranges: []netip.Prefix{netip.MustParsePrefix("30.0.0.0/8")}})
	require.NoError(t, err)
	s, err := e.agent("")
	require.NoError(t, err)
	defer func() { _ = s.Close() }()
	for tool, args := range map[string]map[string]any{"lookup_route": {"address": "20.1.2.3"}, "list_anomalies": {}, "search_routes": {"query": "AS1"}, "list_routers": {}} {
		r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		require.NoError(t, err)
		assert.True(t, r.IsError, tool)
	}
	// Cookies do not count, so that no page can use somebody's session.
	w := e.do(&req{method: "POST", path: "/mcp", body: map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "list_routers", "arguments": map[string]any{}}},
		header: map[string]string{"Cookie": e.login("viewer", password), "Accept": "application/json, text/event-stream"}})
	assert.Contains(t, w.Body.String(), `"isError":true`)
}

func TestAnswer(t *testing.T) {
	e := setup(t)
	e.fleet()
	ctx, now := t.Context(), time.Now()
	require.NoError(t, e.meta.SaveASRanges(ctx, []metastore.ASRange{{First: 65009, Last: 65009, Name: "Neighbor"}}, false))
	_, err := e.meta.RecordAnomalies(ctx, []metastore.Anomaly{{Fingerprint: "x", Kind: "origin-change", Severity: "critical", Title: "New origin", Family: v4, NLRI: "20.0.0.0/8", Details: json.RawMessage("{}"), FirstSeen: now, LastSeen: now}})
	require.NoError(t, err)
	_, err = e.meta.SaveMaintenance(ctx, &metastore.Maintenance{Name: "Line card", StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), Routers: []string{"RR2"}, Locations: []string{}})
	require.NoError(t, err)
	ask := func(q string) (string, []perspective.Point) {
		f := get[perspective.Fleet](e, "/routes/routers?"+q)
		all := []string{}
		for _, p := range f.Answer.Points {
			all = append(all, p.Tone+": "+p.Text)
		}
		return f.Answer.Headline + "\n" + strings.Join(all, "\n"), f.Answer.Points
	}
	text, points := ask("address=20.1.2.3")
	for _, want := range []string{"1 of 2 routers uses next hop 192.0.2.1", "One router has no route", "critical: 20.0.0.0/8 is announced by Neighbor (AS65009). The owner of the prefix did not authorize", "2 changes in 24 hours", "a path was announced, AS path 65003 65009, on rr2", "critical: Open anomaly since", "New origin.", "Planned work goes on until", "Line card"} {
		assert.Contains(t, text, want)
	}
	assert.Equal(t, "critical", points[0].Tone, "the worst comes first")

	text, _ = ask("address=20.1.2.3&at=" + now.Add(-30*time.Minute).UTC().Format(time.RFC3339))
	assert.Contains(t, text, "RPKI valid")
	assert.NotContains(t, text, "Line card", "it goes on now, not then")

	for i := range 25 {
		e.feed.Announce(now.Add(-time.Duration(50-i)*time.Minute), v4, "", "40.0.0.0/8", testdb.Path("65003", 65003))
		e.feed.Withdraw(now.Add(-time.Duration(50-i)*time.Minute+30*time.Second), v4, "", "40.0.0.0/8")
	}
	text, _ = ask("address=40.0.0.0/8")
	assert.Contains(t, text, "No router has a route")
	assert.Contains(t, text, "warning: Unstable")
	assert.Contains(t, text, "a path was withdrawn, on rr2")

	e.feed.Announce(now.Add(-50*time.Hour), v4, "", "50.0.0.0/8", testdb.Path(""), func(_ *pb.Route, a *pb.Attributes) { a.OriginAs = 0 })
	text, _ = ask("address=50.0.0.1")
	assert.Contains(t, text, "comes from inside your network")
	assert.Contains(t, text, "Stable: no change since")
}

func TestAnswerFromOneLocation(t *testing.T) {
	e := setup(t)
	e.fleet()
	now := time.Now()
	for i, r := range []struct{ name, location string }{{"rr1", "Berlin"}, {"rr2", "Oslo"}} {
		addr := fmt.Sprintf("10.0.0.%d", i+1)
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: r.name, Source: "bmp", Router: addr, RouterName: r.name, Location: r.location, Address: addr, ASN: 65000, RIB: "loc-rib", Families: []string{v4}, Since: now, SessionID: 2}))
		e.feed.Peer = &pb.Peer{Id: r.name, Source: "bmp", Router: addr, RouterName: r.name, Address: addr, Asn: 65000, SessionId: 2, Rib: "loc-rib"}
		e.feed.Announce(now.Add(-50*time.Hour), v4, "", "60.0.0.0/8", testdb.Path("65003", 65003))
	}
	e.feed.Announce(now.Add(-time.Minute), v4, "", "60.0.0.0/8", testdb.Path("65004", 65004))
	summary := func(location string) map[string]perspective.Point {
		by := map[string]perspective.Point{}
		for _, p := range get[perspective.Fleet](e, "/routes/routers?address=60.0.0.1&location="+location).Answer.Points {
			if p.Topic != "" {
				by[p.Topic] = p
			}
		}
		return by
	}
	assert.Equal(t, "Stable", summary("berlin")["stability"].Brief, "it moved elsewhere")
	assert.Equal(t, "One change in 24 hours", summary("Oslo")["stability"].Brief)
	assert.Contains(t, summary("Oslo")["stability"].Detail, "Last at ")
	assert.Equal(t, "One change in 24 hours", summary("")["stability"].Brief)
	assert.Equal(t, "Private use (AS65003)", summary("berlin")["origin"].Brief)
}
