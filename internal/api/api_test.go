package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/bogons"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/netbox"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/sources"
	"github.com/jvoss/bgpexplorer/internal/sso"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

const password = "correct horse battery"

type env struct {
	t      *testing.T
	h      http.Handler
	routes *routestore.Store
	meta   *metastore.Store
	rpki   *rpki.Validator
	bogons *bogons.Set
	feed   *testdb.Feed
	keys   map[auth.Role]string
	// serve starts the API again, with a change to its usual settings.
	serve func(change func(*api.Config))
}

func setup(t *testing.T) *env {
	soon := time.Now().Add(time.Hour)
	t.Helper()
	e := &env{t: t, routes: testdb.Routes(t), meta: testdb.Meta(t), rpki: &rpki.Validator{}, bogons: &bogons.Set{}, keys: map[auth.Role]string{}}
	cfg := api.Config{PersonalKeys: true, KeysPauseAfter: 90 * 24 * time.Hour, Proxy: &sso.Proxy{UserHeader: "X-Remote-User", GroupsHeader: "X-Remote-Groups", From: []netip.Prefix{netip.MustParsePrefix("10.8.0.1/32")}}, Roles: sso.Roles{Viewers: []string{"noc"}, Admins: []string{"net-admins"}}, TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}}
	box, err := alert.NewBox(strings.Repeat("k", 32))
	require.NoError(t, err)
	sender, err := alert.NewSender([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, alert.KafkaConfig{})
	require.NoError(t, err)
	deps := api.Deps{Routes: e.routes, Meta: e.meta, RPKI: e.rpki, Bogons: e.bogons, Box: box, Sender: sender, Hub: e.hub(), NetBox: netbox.New(e.meta, box, prometheus.NewRegistry()), Outside: sources.NewSet([]sources.Source{fakeSource{}, &sources.PeeringDB{Client: &sources.Client{HTTP: http.DefaultClient}, Base: exchanges(t)}}, e.meta, prometheus.NewRegistry()), Closing: t.Context().Done()}
	e.serve = func(change func(*api.Config)) {
		c := cfg
		change(&c)
		e.h = api.New(deps, c, prometheus.NewRegistry(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	e.serve(func(*api.Config) {})
	e.feed = &testdb.Feed{T: t, Store: e.routes, Peer: &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1", Asn: 65000, SessionId: 1, Rib: "adj-in-pre"}}
	svc := auth.New(e.meta)
	for _, r := range []auth.Role{auth.Viewer, auth.Operator, auth.Admin} {
		h, err := svc.HashPassword(t.Context(), string(r), password)
		require.NoError(t, err)
		_, err = e.meta.CreateUser(t.Context(), string(r), h, string(r))
		require.NoError(t, err)
	}
	for _, r := range []auth.Role{auth.Viewer, auth.Operator} {
		_, secret, err := svc.CreateKey(t.Context(), &metastore.APIKey{Name: "test", Role: string(r), CreatedBy: "t", ExpiresAt: &soon})
		require.NoError(t, err)
		e.keys[r] = secret
	}
	return e
}

type req struct {
	method, path string
	body         any
	header       map[string]string
	from         string
}

func (e *env) do(r *req) *httptest.ResponseRecorder {
	e.t.Helper()
	var b io.Reader
	if r.body != nil {
		j, err := json.Marshal(r.body)
		require.NoError(e.t, err)
		b = bytes.NewReader(j)
	}
	q := httptest.NewRequestWithContext(e.t.Context(), r.method, "https://bgpx.example"+r.path, b)
	if r.body != nil {
		q.Header.Set("Content-Type", "application/json")
	}
	if r.from != "" {
		q.RemoteAddr = r.from + ":1234"
	}
	for k, v := range r.header {
		q.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, q)
	return w
}

func (e *env) as(role auth.Role, method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	h := map[string]string{"Authorization": "Bearer " + e.keys[role]}
	if role == auth.Admin { // Keys cannot be administrators.
		h = map[string]string{"Cookie": e.login("admin", password)}
	}
	return e.do(&req{method: method, path: "/api/v1" + path, body: body, header: h})
}

func (e *env) login(user, pass string) string {
	e.t.Helper()
	w := e.do(&req{method: "POST", path: "/api/v1/auth/login", body: map[string]string{"username": user, "password": pass}})
	require.Equal(e.t, 200, w.Code, w.Body.String())
	c := w.Result().Cookies()[0]
	return c.Name + "=" + c.Value
}

func get[T any](e *env, path string) T {
	e.t.Helper()
	w := e.as(auth.Viewer, "GET", path, nil)
	require.Equal(e.t, 200, w.Code, w.Body.String())
	var v T
	require.NoError(e.t, json.Unmarshal(w.Body.Bytes(), &v))
	return v
}

type page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}

func TestSessions(t *testing.T) {
	e := setup(t)
	w := e.do(&req{method: "POST", path: "/api/v1/auth/login", body: map[string]string{"username": "Viewer", "password": password}})
	require.Equal(t, 200, w.Code)
	c := w.Result().Cookies()[0]
	assert.True(t, strings.HasPrefix(c.Name, "__Host-"))
	assert.True(t, c.HttpOnly && c.Secure && c.SameSite == http.SameSiteStrictMode && c.Path == "/")
	ck := map[string]string{"Cookie": c.Name + "=" + c.Value}

	w = e.do(&req{method: "GET", path: "/api/v1/auth/me", header: ck})
	assert.JSONEq(t, `{"name":"viewer","role":"viewer","via":"session"}`, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	change := func(old, next string) int {
		return e.do(&req{method: "PUT", path: "/api/v1/auth/password", header: ck, body: map[string]string{"current_password": old, "new_password": next}}).Code
	}
	assert.Equal(t, 422, change("wrong", "another long password"))
	assert.Equal(t, 422, change(password, "i am the viewer account"))
	assert.Equal(t, 204, change(password, "another long password"))
	assert.Equal(t, 401, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: ck}).Code, "a new password ends sessions")

	ck["Cookie"] = e.login("viewer", "another long password")
	assert.Equal(t, 204, e.do(&req{method: "POST", path: "/api/v1/auth/logout", header: ck}).Code)
	assert.Equal(t, 401, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: ck}).Code)
	assert.Equal(t, 403, e.as(auth.Viewer, "PUT", "/auth/password", map[string]string{"current_password": "x", "new_password": "another long password"}).Code)
}

func TestLoginThrottle(t *testing.T) {
	e := setup(t)
	try := func(user, pass, from string, h map[string]string) int {
		return e.do(&req{method: "POST", path: "/api/v1/auth/login", from: from, header: h, body: map[string]string{"username": user, "password": pass}}).Code
	}
	for range 8 {
		assert.Equal(t, 401, try("admin", "guess", "192.0.2.66", nil))
	}
	assert.Equal(t, 429, try("admin", password, "192.0.2.66", nil))
	assert.Equal(t, 429, try("admin", password, "192.0.2.66", map[string]string{"X-Forwarded-For": "198.51.100.1"}), "clients cannot pick their address")
	assert.Equal(t, 200, try("admin", password, "192.0.2.67", nil), "others are not locked out")
	for range 8 {
		assert.Equal(t, 401, try("nobody", "guess", "10.9.0.1", map[string]string{"X-Forwarded-For": "6.6.6.6, 198.51.100.7"}))
	}
	assert.Equal(t, 429, try("nobody", "guess", "10.9.0.2", map[string]string{"X-Forwarded-For": "7.7.7.7, 198.51.100.7, 10.9.0.1"}), "the address behind trusted proxies counts")
	assert.Equal(t, 401, try("nobody", "guess", "10.9.0.1", map[string]string{"X-Forwarded-For": "junk"}))
	for i := range 8 {
		assert.Equal(t, 401, try("nobody", "guess", fmt.Sprintf("2001:db8:7::%x", i+1), nil))
	}
	assert.Equal(t, 429, try("nobody", "guess", "2001:db8:7::99", nil), "a /64 is one client")
	var wrong atomic.Int32
	var all sync.WaitGroup
	for range 40 {
		all.Go(func() {
			if try("admin", "guess", "192.0.2.68", nil) == 401 {
				wrong.Add(1)
			}
		})
	}
	all.Wait()
	assert.EqualValues(t, 8, wrong.Load(), "many at once are no way around it")
	log, err := e.meta.AuditLog(t.Context(), "", "", 0, 1)
	require.NoError(t, err)
	assert.Equal(t, "login.failed", log[0].Action)
}

// TestEveryOperationIsAuthorized walks the API description, so an operation
// added later is covered without touching this test.
func TestEveryOperationIsAuthorized(t *testing.T) {
	e := setup(t)
	w := e.do(&req{method: "GET", path: "/api/v1/openapi.json"})
	require.Equal(t, 200, w.Code)
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Description string `json:"description"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
	require.Greater(t, len(doc.Paths), 25)
	open := []string{}
	for path, ops := range doc.Paths {
		for method, op := range ops {
			p := strings.ReplaceAll(strings.ReplaceAll(path, "{id}", "1"), "{by}", "vni")
			code := e.do(&req{method: strings.ToUpper(method), path: p, from: fmt.Sprintf("192.0.2.%d", len(op.OperationID))}).Code
			if code != 401 {
				open = append(open, op.OperationID)
				continue
			}
			if !strings.Contains(op.Description, "viewer role") {
				w := e.do(&req{method: strings.ToUpper(method), path: p, header: map[string]string{"Authorization": "Bearer " + e.keys[auth.Viewer]}})
				assert.Equal(t, 403, w.Code, "%s as viewer", op.OperationID)
			}
			if strings.Contains(op.Description, "admin role") {
				w := e.do(&req{method: strings.ToUpper(method), path: p, header: map[string]string{"Authorization": "Bearer " + e.keys[auth.Operator]}})
				assert.Equal(t, 403, w.Code, "%s as operator", op.OperationID)
			}
		}
	}
	assert.ElementsMatch(t, []string{"login", "auth-options", "theme"}, open)
	for _, h := range []string{"Bearer bgpx_nope", "Bearer nope", "Basic YTpi"} {
		assert.Equal(t, 401, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: map[string]string{"Authorization": h}}).Code)
	}
}

func TestCrossSiteAndHeaders(t *testing.T) {
	e := setup(t)
	ck := e.login("operator", password)
	body := map[string]any{"name": "RED", "import_targets": []string{}, "export_targets": []string{}}
	for h, want := range map[string]int{"cross-site": 403, "same-site": 403, "same-origin": 200} {
		w := e.do(&req{method: "POST", path: "/api/v1/vrfs", body: body, header: map[string]string{"Cookie": ck, "Sec-Fetch-Site": h}})
		assert.Equal(t, want, w.Code, h)
	}
	assert.Equal(t, 403, e.do(&req{method: "POST", path: "/api/v1/vrfs", body: body, header: map[string]string{"Cookie": ck, "Origin": "https://evil.example"}}).Code)

	w := e.do(&req{method: "GET", path: "/"})
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.NotEmpty(t, w.Header().Get("Strict-Transport-Security"))
	assert.Equal(t, 404, e.do(&req{method: "GET", path: "/api/v1/nope"}).Code)
	assert.Equal(t, 404, e.do(&req{method: "GET", path: "/assets/nope.js"}).Code)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestRateAndConcurrencyLimits(t *testing.T) {
	e := setup(t)
	codes := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			for range 5 {
				c := e.as(auth.Viewer, "GET", "/overview", nil).Code
				mu.Lock()
				codes[c]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Positive(t, codes[200])
	assert.Positive(t, codes[429])
	assert.Len(t, codes, 2)
	assert.Equal(t, 200, e.as(auth.Operator, "GET", "/overview", nil).Code, "limits are per principal")
	big := strings.Repeat("x", 3<<20)
	assert.Equal(t, 413, e.as(auth.Operator, "POST", "/vrfs", map[string]any{"name": big, "import_targets": []string{}, "export_targets": []string{}}).Code)
}

func TestRoutes(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.rpki.Load(strings.NewReader(`{"roas":[{"asn":65002,"prefix":"20.0.0.0/8","maxLength":16,"ta":"ripe"}]}`)))
	now := time.Now()
	const v4 = "ipv4-unicast"
	e.feed.Announce(now.Add(-3*time.Hour), v4, "", "20.0.0.0/8", testdb.Path("65001 65009", 65001, 65009))
	e.feed.Announce(now.Add(-time.Hour), v4, "", "20.0.0.0/8")
	e.feed.Announce(now.Add(-time.Hour), v4, "", "20.1.0.0/16")
	e.feed.Announce(now.Add(-2*time.Hour), v4, "", "30.0.0.0/8")
	e.feed.Withdraw(now.Add(-time.Hour), v4, "", "30.0.0.0/8")
	peer1 := e.feed.Peer
	e.feed.Peer = &pb.Peer{Id: "p2", Source: "bmp", Router: "10.0.0.2", RouterName: "rr2", Address: "10.0.0.2", Asn: 65000, SessionId: 1, Rib: "adj-in-pre"}
	e.feed.Announce(now.Add(-time.Hour), v4, "", "20.0.0.0/8", testdb.Path("65003 65001 65002", 65003, 65001, 65002))
	e.feed.Peer = peer1

	type R = routestore.Route
	assert.Len(t, get[page[R]](e, "/routes").Items, 3)
	assert.Len(t, get[page[R]](e, "/routes?q="+url.QueryEscape("within:20.0.0.0/8 peer:rr1")).Items, 2)
	p1 := get[page[R]](e, "/routes?limit=2")
	require.NotEmpty(t, p1.NextCursor)
	assert.Len(t, get[page[R]](e, "/routes?limit=2&cursor="+url.QueryEscape(p1.NextCursor)).Items, 1)
	past := url.QueryEscape(now.Add(-90 * time.Minute).UTC().Format(time.RFC3339))
	old := get[page[R]](e, "/routes?at="+past)
	assert.Len(t, old.Items, 2)
	assert.Equal(t, routestore.Totals{Paths: 2, Destinations: 2}, get[routestore.Totals](e, "/routes/count?at="+past))

	look := get[page[api.Destination]](e, "/routes/lookup?address=20.2.3.4").Items
	require.Len(t, look, 1)
	assert.Equal(t, "20.0.0.0/8", look[0].Prefix)
	require.Len(t, look[0].Paths, 2)
	assert.Equal(t, "rr1", look[0].Paths[0].Route.RouterName)
	assert.Equal(t, "as-path-length", look[0].Paths[1].Verdict.Step)
	assert.Equal(t, rpki.Valid, look[0].Origins[0].State)
	assert.Equal(t, "ripe", look[0].Origins[0].ROAs[0].TA)
	assert.Empty(t, get[page[api.Destination]](e, "/routes/lookup?address=9.9.9.9").Items)

	views := get[perspective.Fleet](e, "/routes/routers?address=20.1.2.3")
	require.Len(t, views.Routers, 2)
	assert.Equal(t, "20.1.0.0/16", views.Routers[0].Prefix)
	assert.Equal(t, "20.0.0.0/8", views.Routers[1].Prefix, "rr2 lacks the specific")
	assert.Len(t, get[perspective.Fleet](e, "/routes/routers?family=ipv4-unicast&nlri=20.1.0.0/16").Routers, 1)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes/routers?nlri=x", nil).Code)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes/routers", nil).Code)

	v := get[perspective.View](e, "/routes/router?address=20.1.2.3&router=rr1")
	assert.Equal(t, "20.1.0.0/16", v.Selected[0].NLRI)
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", "/routes/router?address=20.1.2.3&router=nobody", nil).Code)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes/router?address=x&router=rr1", nil).Code)
	ds := get[page[routestore.DestinationSummary]](e, "/routes/destinations?limit=1")
	require.Len(t, ds.Items, 1)
	assert.EqualValues(t, 2, ds.Items[0].Routers)
	assert.Len(t, get[page[routestore.DestinationSummary]](e, "/routes/destinations?limit=5&cursor="+url.QueryEscape(ds.NextCursor)).Items, 1)
	hist := get[struct {
		Marks   []routestore.Mark
		Moments []routestore.Moment
	}](e, "/routes/history?nlri=20.0.0.0/8&marks=60")
	assert.NotEmpty(t, hist.Marks)
	assert.NotEmpty(t, hist.Moments)

	d := get[api.Destination](e, "/routes/detail?family=ipv4-unicast&nlri=20.0.0.0/8&at="+past)
	assert.Equal(t, rpki.Invalid, d.Origins[0].State)
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", "/routes/detail?family=ipv4-unicast&nlri=nope", nil).Code)

	ev := get[page[R]](e, "/events?nlri=20.0.0.0/8&q=peer:rr1").Items
	require.Len(t, ev, 2)
	assert.Greater(t, ev[0].ID, ev[1].ID)
	assert.Len(t, get[page[R]](e, "/events?nlri=20.0.0.0/8&q=peer:rr1&before="+ev[0].ID).Items, 1)
	assert.Empty(t, get[page[R]](e, "/events?q=peer:rr1&after="+get[page[R]](e, "/events?q=peer:rr1").Items[0].ID).Items)

	ch := get[page[routestore.Change]](e, "/diff?from="+past).Items
	kinds := map[string]string{}
	for _, c := range ch {
		kinds[c.NLRI+c.RouterName] = c.Change
	}
	assert.Equal(t, map[string]string{"20.0.0.0/8rr1": "changed", "20.0.0.0/8rr2": "added", "20.1.0.0/16rr1": "added", "30.0.0.0/8rr1": "removed"}, kinds)

	for path, msg := range map[string]string{
		"/routes?q=hello": "not recognized", "/routes?q=vrf:NOPE": "no VRF named", "/routes?cursor=zzz": "cursor", "/routes?limit=100000": "limit",
		"/routes?q=ipv4-unicast&family=vpnv4": "different address family", "/routes/count?q=hello": "not recognized", "/routes/lookup?address=x": "not an IP address",
		"/events?before=x": "event ID", "/events?q=hello": "not recognized", "/diff?from=2999-01-01T00:00:00Z": "before its end", "/diff?q=hello&from=" + past: "not recognized", "/routes?bogus=1": "bogus",
		"/routes/destinations?q=hello": "not recognized", "/routes/destinations?cursor=zzz": "cursor", "/routes/history?q=hello": "not recognized", "/routes/history?from=2999-01-01T00:00:00Z": "before its end",
	} {
		w := e.as(auth.Viewer, "GET", path, nil)
		assert.Equal(t, 422, w.Code, path)
		assert.Contains(t, w.Body.String(), msg, path)
	}
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", "/routes/lookup?address=1.1.1.1&vrf=NOPE", nil).Code)
}

func TestVRFs(t *testing.T) {
	e := setup(t)
	now := time.Now().Add(-time.Minute)
	e.feed.Announce(now, "vpnv4", "65000:1", "10.0.0.0/24", testdb.Targets("65000:1"), testdb.NextHop("192.0.2.1"))
	e.feed.Announce(now, "vpnv4", "65000:2", "10.0.0.0/24", testdb.Targets("65000:1", "65000:9"), testdb.NextHop("192.0.2.2"))
	e.feed.Announce(now, "vpnv4", "65000:3", "10.0.0.0/16", testdb.Targets("65000:2"), testdb.NextHop("192.0.2.3"))

	vrf := func(name string, imp, exp []string) map[string]any {
		return map[string]any{"name": name, "customer": "Acme", "import_targets": imp, "export_targets": exp}
	}
	w := e.as(auth.Operator, "POST", "/vrfs/import", map[string]any{"vrfs": []any{
		vrf("RED", []string{"target:65000:1", "65000:1"}, []string{"65000:1"}),
		vrf("HUB", []string{"65000:1", "65000:2"}, []string{"65000:2"}), vrf("NONE", []string{}, []string{}),
	}})
	require.Equal(t, 200, w.Code, w.Body.String())
	vs := get[page[metastore.VRF]](e, "/vrfs").Items
	require.Len(t, vs, 3)
	assert.Equal(t, []string{"65000:1"}, vs[2].Import)
	red, hub := vs[2].ID, vs[0].ID

	type detail struct {
		Members          []routestore.Member
		Totals           routestore.Totals
		Sources, Targets []api.VRFRef
	}
	d := get[detail](e, fmt.Sprintf("/vrfs/%d", hub))
	assert.Len(t, d.Members, 1, "where its own routes come from")
	assert.Equal(t, uint64(3), d.Totals.Paths)
	assert.Equal(t, "RED", d.Sources[0].Name)
	assert.Empty(t, d.Targets)
	assert.Equal(t, "HUB", get[detail](e, fmt.Sprintf("/vrfs/%d", red)).Targets[0].Name)

	look := get[page[api.Destination]](e, "/routes/lookup?address=10.0.0.1&vrf=red").Items
	require.Len(t, look, 1, "distinguishers compete inside a VRF")
	assert.Len(t, look[0].Paths, 2)
	assert.Len(t, look[0].ImportedBy, 2)
	assert.Equal(t, "RED", look[0].ExportedBy[0].Name)
	assert.Empty(t, get[page[api.Destination]](e, "/routes/lookup?address=10.0.0.1&vrf=NONE").Items)
	assert.Len(t, get[perspective.Fleet](e, "/routes/routers?address=10.0.0.1&vrf=RED").Routers, 1)
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", "/routes/routers?address=10.0.0.1&vrf=NONE", nil).Code)
	assert.Len(t, get[page[routestore.Route]](e, "/routes?q=vrf:HUB").Items, 3)

	type found struct {
		Items []metastore.VRF
		Total int
	}
	for q, want := range map[string]string{"q=hu": "HUB", "q=acme&after=HUB&limit=1": "NONE", "q=65000:2": "HUB"} {
		p := get[found](e, "/vrfs?"+q)
		require.Len(t, p.Items, 1, q)
		assert.Equal(t, want, p.Items[0].Name)
	}
	assert.Equal(t, 3, get[found](e, "/vrfs?limit=1").Total)
	assert.Empty(t, get[found](e, "/vrfs?q=%25").Items, "a percent sign is only a percent sign")
	unknown := get[struct {
		Items          []api.TargetInfo
		Total, Unknown int
	}](e, "/route-targets?unknown=true")
	require.Len(t, unknown.Items, 1)
	assert.Equal(t, "65000:9", unknown.Items[0].RouteTarget)
	assert.Equal(t, 1, unknown.Unknown)
	assert.Len(t, get[page[api.TargetInfo]](e, "/route-targets?q=:1&offset=0").Items, 1)

	topo := get[struct{ Edges []api.Edge }](e, "/vrfs/topology")
	assert.Equal(t, []api.Edge{{From: red, To: hub, RouteTargets: []string{"65000:1"}}}, topo.Edges)
	rts := map[string]api.TargetInfo{}
	for _, x := range get[page[api.TargetInfo]](e, "/route-targets").Items {
		rts[x.RouteTarget] = x
	}
	assert.Len(t, rts["65000:1"].ImportedBy, 2)
	assert.Empty(t, rts["65000:9"].ImportedBy)

	path := fmt.Sprintf("/vrfs/%d", red)
	assert.Equal(t, 409, e.as(auth.Operator, "POST", "/vrfs", vrf("RED", nil2(), nil2())).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "POST", "/vrfs", vrf("X", []string{"junk"}, nil2())).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "POST", "/vrfs", vrf(`a"b`, nil2(), nil2())).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "POST", "/vrfs/import", map[string]any{"vrfs": []any{vrf("A", nil2(), nil2()), vrf("A", nil2(), nil2())}}).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "POST", "/vrfs/import", map[string]any{"vrfs": []any{vrf("A", []string{"x"}, nil2())}}).Code)
	assert.Equal(t, 200, e.as(auth.Operator, "PUT", path, vrf("CRIMSON", nil2(), nil2())).Code)
	assert.Equal(t, 204, e.as(auth.Operator, "DELETE", path, nil).Code)
	assert.Equal(t, 404, e.as(auth.Operator, "DELETE", path, nil).Code)
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", path, nil).Code)
}

func nil2() []string { return []string{} }

func TestNeighbors(t *testing.T) {
	e := setup(t)
	op := func(method, path string, body any) (int, string) {
		w := e.as(auth.Operator, method, path, body)
		return w.Code, w.Body.String()
	}
	code, body := op("POST", "/neighbors", map[string]any{"address": " 10.1.7.9/16 ", "asn": 65000, "password": "s3cret"})
	require.Equal(t, 200, code, body)
	assert.NotContains(t, body, "s3cret")
	n := get[struct {
		Items []api.NeighborInfo `json:"items"`
	}](e, "/neighbors").Items
	require.Len(t, n, 1)
	assert.Equal(t, "10.1.0.0/16", n[0].Address)
	assert.True(t, n[0].Dynamic && n[0].HasPassword && n[0].Enabled)
	id := fmt.Sprintf("/neighbors/%d", n[0].ID)

	code, body = op("PUT", id, map[string]any{"address": "10.1.0.0/16", "asn": 65001})
	require.Equal(t, 200, code, body)
	assert.Contains(t, body, `"has_password":true`, "a password that is left out stays")
	_, body = op("PUT", id, map[string]any{"address": "10.1.0.0/16", "password": ""})
	assert.Contains(t, body, `"has_password":false`)

	for want, in := range map[string]map[string]any{
		"neither an IP address": {"address": "x"},
		"connect needs":         {"address": "10.2.0.0/16", "connect": true},
		"hold time":             {"address": "10.2.0.1", "hold_time": 1},
		"families":              {"address": "10.2.0.1", "families": []string{"ipx"}},
		"addresses":             {"address": "10.2.0.1", "protocol": "bmp", "addresses": []string{"x"}},
		"quotation marks":       {"address": "10.2.0.1", "location": "a\"b"},
	} {
		code, body := op("POST", "/neighbors", in)
		assert.Equal(t, 422, code, want)
		assert.Contains(t, body, want)
	}
	code, _ = op("POST", "/neighbors", map[string]any{"address": "10.1.0.0/16", "collectors": []string{"col-1"}})
	assert.Equal(t, 409, code, "an entry for every collector exists")
	code, body = op("POST", "/neighbors", map[string]any{"address": "10.1.0.0/16", "protocol": "bmp", "password": "s3cret"})
	assert.Equal(t, 200, code)
	assert.Contains(t, body, `"has_password":true`)
	many := map[string]any{"neighbors": []any{map[string]any{"address": "10.1.0.0/16", "asn": 65009}, map[string]any{"address": "127.0.0.9", "name": "x"}}}
	code, body = op("POST", "/neighbors/import", many)
	require.Equal(t, 200, code, body)
	code, _ = op("POST", "/neighbors/import", map[string]any{"neighbors": []any{map[string]any{"address": "1.1.1.1"}, map[string]any{"address": "?"}}})
	assert.Equal(t, 422, code)
	assert.Len(t, get[struct {
		Items []api.NeighborInfo `json:"items"`
	}](e, "/neighbors").Items, 3, "replaced one, added one, and nothing from the bad list")
	code, _ = op("DELETE", id, nil)
	assert.Less(t, code, 300)
	code, _ = op("DELETE", id, nil)
	assert.Equal(t, 404, code)

	code, body = op("POST", "/locations", map[string]any{"name": "Berlin", "ranges": []string{"10.1.0.0/16"}})
	require.Less(t, code, 300, body)
	code, _ = op("POST", "/locations", map[string]any{"name": "Berlin", "ranges": []string{}})
	assert.Equal(t, 409, code)
	code, body = op("POST", "/locations", map[string]any{"name": "Bonn", "ranges": []string{"10.1.0.0/16"}})
	assert.Equal(t, 422, code)
	assert.Contains(t, body, "Berlin and Bonn both have 10.1.0.0/16")
	code, _ = op("POST", "/locations", map[string]any{"name": "Bonn", "ranges": []string{"x"}})
	assert.Equal(t, 422, code)
	code, _ = op("POST", "/locations/import", map[string]any{"locations": []any{map[string]any{"name": "Berlin", "ranges": []string{"10.9.0.0/16"}}, map[string]any{"name": "Bonn", "ranges": []string{"10.1.0.0/16"}}}})
	assert.Less(t, code, 300)
	ls := get[struct {
		Items []metastore.Location `json:"items"`
	}](e, "/locations").Items
	require.Len(t, ls, 2)
	code, _ = op("PUT", fmt.Sprintf("/locations/%d", ls[0].ID), map[string]any{"name": "Potsdam", "ranges": []string{"10.9.0.0/16"}})
	assert.Less(t, code, 300)
	code, _ = op("PUT", "/locations/99999", map[string]any{"name": "Nowhere", "ranges": []string{}})
	assert.Equal(t, 404, code)
	code, _ = op("DELETE", fmt.Sprintf("/locations/%d", ls[0].ID), nil)
	assert.Less(t, code, 300)
	code, _ = op("DELETE", fmt.Sprintf("/locations/%d", ls[0].ID), nil)
	assert.Equal(t, 404, code)
}

func TestASNames(t *testing.T) {
	e := setup(t)
	op := func(method, path string, body any) (int, string) {
		w := e.as(auth.Operator, method, path, body)
		return w.Code, w.Body.String()
	}
	type own struct {
		Items  []metastore.ASRange `json:"items"`
		Public int                 `json:"public"`
		Loaded *time.Time          `json:"public_loaded_at"`
	}
	assert.Nil(t, get[own](e, "/as-names/own").Loaded)
	code, body := op("PUT", "/as-names/public", map[string]any{"list": "13335 CLOUDFLARENET, US\n174 COGENT-174, US\n65001 WRONG\n" + strings.Repeat("# padding\n", 300_000)})
	require.Less(t, code, 300, body)
	code, _ = op("PUT", "/as-names/public", map[string]any{"list": "<html>"})
	assert.Equal(t, 422, code)
	for _, in := range []map[string]any{{"first": 65000, "last": 65099, "name": "Customer sites"}, {"first": 65001, "name": "Berlin site", "description": "Fiber ring"}, {"first": 174, "name": "Cogent"}} {
		code, body = op("POST", "/as-names/own", in)
		require.Less(t, code, 300, body)
	}
	code, _ = op("POST", "/as-names/own", map[string]any{"first": 174, "name": "Again"})
	assert.Equal(t, 409, code)
	code, _ = op("POST", "/as-names/own", map[string]any{"first": 200, "last": 100, "name": "Backwards"})
	assert.Equal(t, 422, code)
	names := map[int64]string{}
	for _, n := range get[struct {
		Items []metastore.ASName `json:"items"`
	}](e, "/as-names?asn=13335,174,65001,65002,64512,9999").Items {
		names[n.ASN] = n.Source + " " + n.Name + " " + n.Public
	}
	assert.Equal(t, map[int64]string{13335: "public CLOUDFLARENET, US ", 174: "own Cogent COGENT-174, US", 65001: "own Berlin site WRONG", 65002: "own Customer sites ", 64512: "reserved Private use ", 9999: "none  "}, names)
	terms := func(q string) []string {
		var out []string
		for _, s := range get[struct {
			Items []api.Suggestion `json:"items"`
		}](e, "/search/suggestions?q="+url.QueryEscape(q)).Items {
			out = append(out, s.Term)
		}
		return out
	}
	assert.Equal(t, []string{"AS13335"}, terms("cloudf"))
	assert.Equal(t, []string{"origin:65001"}, terms("origin:fiber"))
	assert.Equal(t, []string{"AS174"}, terms("cogent"), "an own name replaces the public one")

	code, _ = op("PUT", "/as-names/public", map[string]any{"list": "13335 Cloudflare"})
	assert.Less(t, code, 300)
	o := get[own](e, "/as-names/own")
	assert.Equal(t, 1, o.Public)
	assert.NotNil(t, o.Loaded)
	require.Len(t, o.Items, 3)
	id := fmt.Sprintf("/as-names/own/%d", o.Items[0].ID)
	code, _ = op("PUT", id, map[string]any{"first": 174, "name": "Cogent Communications"})
	assert.Less(t, code, 300)
	code, _ = op("POST", "/as-names/own/import", map[string]any{"names": []any{map[string]any{"first": 174, "name": "Replaced"}, map[string]any{"first": 5, "name": "New"}}})
	assert.Less(t, code, 300)
	assert.Len(t, get[own](e, "/as-names/own").Items, 4)
	code, _ = op("DELETE", id, nil)
	assert.Less(t, code, 300)
	code, _ = op("PUT", id, map[string]any{"first": 174, "name": "Gone"})
	assert.Equal(t, 404, code)
	code, _ = op("DELETE", id, nil)
	assert.Equal(t, 404, code)
	assert.Equal(t, 403, e.as(auth.Viewer, "PUT", "/as-names/public", map[string]any{"list": "1 x"}).Code)
}

func TestAnomalyKinds(t *testing.T) {
	e := setup(t)
	_, err := e.meta.RecordAnomalies(t.Context(), []metastore.Anomaly{{Fingerprint: "x", Kind: "rpki-invalid", Severity: "warning", Title: "x", LastSeen: time.Now()}})
	require.NoError(t, err)
	kinds := func() map[string]api.KindInfo {
		out := map[string]api.KindInfo{}
		for _, k := range get[struct {
			Items []api.KindInfo `json:"items"`
		}](e, "/anomalies/kinds").Items {
			out[k.Kind] = k
		}
		return out
	}
	assert.True(t, kinds()["rpki-invalid"].Enabled)
	assert.Equal(t, 403, e.as(auth.Viewer, "PUT", "/anomalies/kinds/rpki-invalid", map[string]any{"enabled": false}).Code)
	assert.Less(t, e.as(auth.Operator, "PUT", "/anomalies/kinds/rpki-invalid", map[string]any{"enabled": false}).Code, 300)
	assert.Equal(t, 404, e.as(auth.Operator, "PUT", "/anomalies/kinds/nonsense", map[string]any{"enabled": false}).Code)
	k := kinds()["rpki-invalid"]
	assert.False(t, k.Enabled)
	assert.NotEmpty(t, k.UpdatedBy)
	as, err := e.meta.Anomalies(t.Context(), metastore.AnomalyFilter{Status: "open", Limit: 5})
	require.NoError(t, err)
	assert.Empty(t, as, "what was open is closed")
	assert.Less(t, e.as(auth.Operator, "PUT", "/anomalies/kinds/rpki-invalid", map[string]any{"enabled": true}).Code, 300)
	assert.True(t, kinds()["rpki-invalid"].Enabled)

	assert.Less(t, e.as(auth.Operator, "PUT", "/anomalies/kinds/rpki-invalid", map[string]any{"enabled": true, "scope": "mine"}).Code, 300)
	assert.Less(t, e.as(auth.Operator, "PUT", "/anomalies/kinds/rpki-invalid", map[string]any{"enabled": true}).Code, 300)
	assert.Equal(t, "mine", kinds()["rpki-invalid"].Scope, "it stays when nobody mentions it")
	assert.True(t, kinds()["rpki-invalid"].Scoped)
	assert.False(t, kinds()["session-down"].Scoped)
	assert.Equal(t, 422, e.as(auth.Operator, "PUT", "/anomalies/kinds/session-down", map[string]any{"enabled": true, "scope": "mine"}).Code)
}

func TestAnomalyScope(t *testing.T) {
	e := setup(t)
	a := get[api.ScopeInfo](e, "/anomalies/scope")
	assert.Equal(t, "all", a.Scope, "nothing is hidden until somebody asks for it")
	assert.NotNil(t, a.Networks)
	assert.Less(t, e.as(auth.Operator, "POST", "/as-names/own", map[string]any{"first": 64500, "name": "Us", "ours": true}).Code, 300)
	body := func(ps ...string) map[string]any { return map[string]any{"scope": "mine", "prefixes": ps} }
	assert.Equal(t, 403, e.as(auth.Viewer, "PUT", "/anomalies/scope", body("20.0.0.0/8")).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "PUT", "/anomalies/scope", body("::/0")).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "PUT", "/anomalies/scope", body("nonsense")).Code)
	assert.Less(t, e.as(auth.Operator, "PUT", "/anomalies/scope", body("20.0.0.1/8", "2600::/32")).Code, 300)
	a = get[api.ScopeInfo](e, "/anomalies/scope")
	assert.Equal(t, "mine", a.Scope)
	assert.Equal(t, "[20.0.0.0/8 2600::/32]", fmt.Sprint(a.Prefixes))
	require.Len(t, a.Networks, 1)
	assert.EqualValues(t, 64500, a.Networks[0].First)
}

func TestSuggestionsAndLocations(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	for i, r := range []struct{ name, location string }{{"ber-pe1", "Berlin"}, {"ber-pe2", "Berlin"}, {"nyc-pe1", "New York"}} {
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: r.name, Source: "bgp", Router: fmt.Sprintf("10.0.0.%d", i+1), RouterName: r.name,
			Location: r.location, Families: []string{}, Since: time.Now(), SessionID: 1}))
	}
	require.NoError(t, e.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "BER LAB", Import: []string{"65000:1"}, Export: []string{}}}))
	terms := func(q string) []string {
		var out []string
		for _, s := range get[struct {
			Items []api.Suggestion `json:"items"`
		}](e, "/search/suggestions?q="+url.QueryEscape(q)).Items {
			out = append(out, s.Term)
		}
		return out
	}
	assert.Contains(t, terms(""), "location:")
	assert.Equal(t, []string{`location:"New York"`}, terms("location:new"))
	assert.Equal(t, []string{"router:ber-pe1", "router:ber-pe2"}, terms("router:ber"))
	assert.Equal(t, []string{`vrf:"BER LAB"`}, terms(`vrf:"BER L`))
	assert.Equal(t, []string{"table:vpn"}, terms("table:v"))
	assert.Contains(t, terms("family:vpn"), "family:vpnv4")
	assert.Subset(t, terms("Berl"), []string{"location:Berlin"})
	assert.Empty(t, terms("10.0.0.0/8"), "an address means itself")
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes/routers?address=10.0.0.1&location=Atlantis", nil).Code)
	assert.Len(t, get[perspective.Fleet](e, "/routes/routers?address=10.0.0.1&location=berlin").Routers, 2)
	assert.Equal(t, 200, e.as(auth.Viewer, "GET", "/routes?q=location:Berlin", nil).Code)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes?q=location:Atlantis", nil).Code)
}

func TestNetworkAndAnalytics(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	now := time.Now()
	for _, c := range []string{"col-1", "col-2"} {
		require.NoError(t, e.meta.CollectorOnline(ctx, &metastore.Collector{ID: c, BootID: 1}))
	}
	require.NoError(t, e.meta.CollectorOffline(ctx, "col-2", ""))
	p := &metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", Families: []string{"vpnv4"}, Since: now, SessionID: 1}
	require.NoError(t, e.meta.PeerUp(ctx, p))
	p2 := &metastore.Peer{Collector: "col-1", ID: "p2", RouterName: "rr2", Families: []string{}, Since: now, SessionID: 1}
	require.NoError(t, e.meta.PeerUp(ctx, p2))
	require.NoError(t, e.meta.PeerDown(ctx, p2, now, "hold timer"))
	for i := range 4 {
		e.feed.Announce(now.Add(-time.Duration(10-i)*time.Minute), "ipv4-unicast", "", "20.0.0.0/8")
		e.feed.Withdraw(now.Add(-time.Duration(10-i)*time.Minute+time.Second), "ipv4-unicast", "", "20.0.0.0/8")
	}
	e.feed.Announce(now.Add(-time.Minute), "ipv4-unicast", "", "20.0.0.0/8")
	testdb.Sample(t, e.routes, now, nil)
	require.NoError(t, e.rpki.Load(strings.NewReader(`{"roas":[{"asn":1,"prefix":"20.0.0.0/8","maxLength":8}]}`)))
	_, err := e.meta.RecordAnomalies(ctx, []metastore.Anomaly{{Fingerprint: "x", Kind: "route-leak", Severity: "critical", Title: "Leak", LastSeen: now, Details: json.RawMessage(`{"leaker":1}`)}})
	require.NoError(t, err)

	o := get[map[string]any](e, "/overview")
	for k, want := range map[string]float64{"peers_up": 1, "peers_down": 1, "collectors_online": 1, "collectors_offline": 1, "roas": 1} {
		assert.InDelta(t, want, o[k], 0, k)
	}
	assert.Len(t, get[page[metastore.Collector]](e, "/collectors").Items, 2)
	ps := get[page[api.PeerInfo]](e, "/peers").Items
	require.Len(t, ps, 2)
	assert.Equal(t, map[string]uint64{"ipv4-unicast": 1}, ps[0].Routes)
	assert.Len(t, get[page[metastore.PeerEvent]](e, "/peers/events").Items, 3)
	assert.NotEmpty(t, get[page[routestore.ChurnPoint]](e, "/analytics/churn").Items)
	assert.NotEmpty(t, get[page[routestore.SizePoint]](e, "/analytics/sizes").Items)
	assert.Equal(t, []routestore.Bucket{{Key: "65002", Count: 1}}, get[page[routestore.Bucket]](e, "/analytics/distribution/origin_as?family=ipv4-unicast").Items)
	assert.Len(t, get[page[routestore.Bucket]](e, "/analytics/distribution/neighbor_as?router=rr1").Items, 1)
	assert.Empty(t, get[page[routestore.Bucket]](e, "/analytics/distribution/neighbor_as?router=rr9").Items)
	assert.Len(t, get[page[routestore.Flapper]](e, "/analytics/flapping").Items, 1)
	egress := get[page[perspective.EgressRow]](e, "/analytics/egress").Items
	require.NotEmpty(t, egress)
	assert.NotEmpty(t, egress[0].Uses)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/analytics/egress?family=ipx", nil).Code)
	bad := url.Values{"from": {"2999-01-01T00:00:00Z"}}.Encode()
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/analytics/churn?"+bad, nil).Code)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/analytics/sizes?"+bad, nil).Code)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/analytics/distribution/nope", nil).Code)

	as := get[page[metastore.Anomaly]](e, "/anomalies?status=open").Items
	require.Len(t, as, 1)
	assert.JSONEq(t, `{"leaker":1}`, string(as[0].Details))
	w := e.as(auth.Operator, "PATCH", fmt.Sprintf("/anomalies/%d", as[0].ID), map[string]string{"status": "acknowledged", "note": "called them"})
	assert.Equal(t, 200, w.Code, w.Body.String())
	assert.Equal(t, 404, e.as(auth.Operator, "PATCH", "/anomalies/999", map[string]string{"status": "open"}).Code)
	assert.Empty(t, get[page[metastore.Anomaly]](e, "/anomalies?status=open").Items)

	assert.Equal(t, 204, e.as(auth.Admin, "DELETE", "/collectors/col-2", nil).Code)
	assert.Equal(t, 404, e.as(auth.Admin, "DELETE", "/collectors/col-2", nil).Code)
}

func TestAdministration(t *testing.T) {
	e := setup(t)
	user := map[string]any{"username": "Noc", "password": "a fine passphrase", "role": "viewer"}
	w := e.as(auth.Admin, "POST", "/users", user)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "argon2")
	var u metastore.User
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &u))
	assert.Equal(t, 409, e.as(auth.Admin, "POST", "/users", user).Code)
	user["username"], user["password"] = "carol", "i am carol and proud"
	assert.Equal(t, 422, e.as(auth.Admin, "POST", "/users", user).Code)

	path := fmt.Sprintf("/users/%d", u.ID)
	ck := e.login("noc", "a fine passphrase")
	assert.Equal(t, 204, e.as(auth.Admin, "PATCH", path, map[string]any{"role": "operator", "disabled": true}).Code)
	assert.Equal(t, 401, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: map[string]string{"Cookie": ck}}).Code, "disabling ends sessions")
	assert.Equal(t, 204, e.as(auth.Admin, "PUT", path+"/password", map[string]any{"password": "yet another secret"}).Code)
	assert.Equal(t, 422, e.as(auth.Admin, "PUT", path+"/password", map[string]any{"password": "noc noc noc noc"}).Code)
	assert.Equal(t, 404, e.as(auth.Admin, "PUT", "/users/999/password", map[string]any{"password": "yet another secret"}).Code)
	assert.Equal(t, 404, e.as(auth.Admin, "PATCH", "/users/999", map[string]any{"role": "viewer", "disabled": false}).Code)
	var admin int64
	w = e.as(auth.Admin, "GET", "/users", nil)
	var us page[metastore.User]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &us))
	for _, x := range us.Items {
		if x.Username == "admin" {
			admin = x.ID
		}
	}
	assert.Equal(t, 409, e.as(auth.Admin, "PATCH", fmt.Sprintf("/users/%d", admin), map[string]any{"role": "viewer", "disabled": false}).Code, "the last administrator stays")

	w = e.as(auth.Admin, "POST", "/api-keys", map[string]any{"name": "grafana", "role": "viewer", "expires_in_days": 30})
	require.Equal(t, 200, w.Code, w.Body.String())
	var k struct {
		Key    metastore.APIKey
		Secret string
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &k))
	h := map[string]string{"Authorization": "Bearer " + k.Secret}
	assert.Equal(t, 200, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: h}).Code)
	assert.NotContains(t, e.as(auth.Admin, "GET", "/api-keys", nil).Body.String(), k.Secret)
	kp := fmt.Sprintf("/api-keys/%d", k.Key.ID)
	assert.Equal(t, 204, e.as(auth.Admin, "DELETE", kp, nil).Code)
	assert.Equal(t, 404, e.as(auth.Admin, "DELETE", kp, nil).Code)
	assert.Equal(t, 401, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: h}).Code)
	assert.Equal(t, 422, e.as(auth.Admin, "POST", "/api-keys", map[string]any{"name": "x", "role": "admin", "expires_in_days": 30}).Code, "no administrator keys")

	log := e.as(auth.Admin, "GET", "/audit", nil).Body.String()
	for _, a := range []string{"user.create", "user.update", "user.password", "key.create", "key.revoke"} {
		assert.Contains(t, log, a)
	}
	assert.NotContains(t, log, k.Secret)
}

// TestStorageFailureLeaksNothing closes the databases under the server.
func TestStorageFailureLeaksNothing(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.routes.Close())
	w := e.as(auth.Viewer, "GET", "/routes", nil)
	assert.Equal(t, 503, w.Code)
	assert.NotContains(t, strings.ToLower(w.Body.String()), "clickhouse")
	for _, p := range []string{"/overview", "/route-targets", "/diff?from=2020-01-01T00:00:00Z", "/routes/lookup?address=1.1.1.1", "/routes/detail?family=vpnv4&nlri=x", "/events"} {
		assert.Equal(t, 503, e.as(auth.Viewer, "GET", p, nil).Code, p)
	}
	e.meta.Close()
	w = e.as(auth.Viewer, "GET", "/routes", nil)
	assert.Equal(t, 503, w.Code)
	assert.Equal(t, 500, e.do(&req{method: "POST", path: "/api/v1/auth/login", body: map[string]string{"username": "a", "password": "b"}}).Code)
}

func TestAlerts(t *testing.T) {
	e := setup(t)
	status := 200
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer hook.Close()
	dest := map[string]any{"name": "noc", "kind": "webhook", "url": hook.URL + "/T0KEN"}
	w := e.as(auth.Admin, "POST", "/alerts/destinations", dest)
	require.Equal(t, 200, w.Code, w.Body.String())
	var d struct {
		Destination metastore.AlertDestination
		Secret      string
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
	assert.NotEmpty(t, d.Secret)
	assert.NotContains(t, e.as(auth.Viewer, "GET", "/alerts/destinations", nil).Body.String(), "T0KEN")
	assert.Equal(t, 409, e.as(auth.Admin, "POST", "/alerts/destinations", dest).Code)
	assert.Equal(t, 422, e.as(auth.Admin, "POST", "/alerts/destinations", map[string]any{"name": "x", "kind": "webhook", "url": "file:///etc/passwd"}).Code)
	assert.Equal(t, 409, e.as(auth.Admin, "POST", "/alerts/destinations", map[string]any{"name": "x", "kind": "kafka", "topic": "routes"}).Code)

	path := fmt.Sprintf("/alerts/destinations/%d", d.Destination.ID)
	assert.JSONEq(t, `{"delivered":true}`, e.as(auth.Admin, "POST", path+"/test", nil).Body.String())
	status = 500
	assert.Contains(t, e.as(auth.Admin, "POST", path+"/test", nil).Body.String(), "status 500")
	assert.Equal(t, 404, e.as(auth.Admin, "POST", "/alerts/destinations/999/test", nil).Code)

	rule := map[string]any{"name": "leaks", "enabled": true, "source": "route", "selector": map[string]any{"query": "within:10.0.0.0/8"}, "destination_id": d.Destination.ID}
	w = e.as(auth.Operator, "POST", "/alerts/rules", rule)
	require.Equal(t, 200, w.Code, w.Body.String())
	var r metastore.AlertRule
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r))
	assert.Equal(t, 409, e.as(auth.Admin, "DELETE", path, nil).Code, "a rule uses it")
	rule["selector"] = map[string]any{"query": "nonsense"}
	rp := fmt.Sprintf("/alerts/rules/%d", r.ID)
	assert.Equal(t, 422, e.as(auth.Operator, "PUT", rp, rule).Code)
	rule["source"], rule["selector"] = "session", map[string]any{"events": []string{"announce"}}
	assert.Equal(t, 422, e.as(auth.Operator, "PUT", rp, rule).Code)
	rule["selector"] = map[string]any{"events": []string{"down"}}
	assert.Equal(t, 200, e.as(auth.Operator, "PUT", rp, rule).Code)
	assert.Len(t, get[page[metastore.AlertRule]](e, "/alerts/rules").Items, 1)
	assert.Equal(t, 204, e.as(auth.Operator, "DELETE", rp, nil).Code)
	assert.Equal(t, 204, e.as(auth.Admin, "DELETE", path, nil).Code)
	assert.Equal(t, 404, e.as(auth.Admin, "DELETE", path, nil).Code)
}

// Pages show these counts in the menu, and ask again only once after a change.
func TestCountsFollowChanges(t *testing.T) {
	e := setup(t)
	now := time.Now().UTC()
	as := []metastore.Anomaly{}
	for _, f := range []string{"x", "y"} {
		as = append(as, metastore.Anomaly{Fingerprint: f, Kind: "route-leak", Severity: "critical", Title: "Leak", LastSeen: now, Details: json.RawMessage(`{}`)})
	}
	_, err := e.meta.RecordAnomalies(t.Context(), as)
	require.NoError(t, err)
	type counts struct {
		Open []metastore.AnomalyCount `json:"open_anomalies"`
		Down int                      `json:"peers_down"`
	}
	soon := func(what string, ok func(counts) bool) {
		t.Helper()
		// Less than answers are kept for.
		assert.Eventually(t, func() bool { return ok(get[counts](e, "/overview")) }, 2*time.Second, 50*time.Millisecond, what)
	}
	open := func(n int64) func(counts) bool {
		return func(c counts) bool { return n == 0 && len(c.Open) == 0 || len(c.Open) == 1 && c.Open[0].Count == n }
	}
	soon("two are open", open(2))
	for i, a := range get[page[metastore.Anomaly]](e, "/anomalies?status=open").Items {
		status := []string{"acknowledged", "resolved"}[i]
		require.Equal(t, 200, e.as(auth.Operator, "PATCH", fmt.Sprintf("/anomalies/%d", a.ID), map[string]string{"status": status}).Code)
		soon(status, open(int64(1-i)))
	}
	p := &metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", Families: []string{}, Since: now, SessionID: 1}
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, e.meta.PeerUp(t.Context(), p))
	soon("no session is down", func(c counts) bool { return c.Down == 0 })
	require.NoError(t, e.meta.PeerDown(t.Context(), p, now, "hold timer"))
	soon("one is", func(c counts) bool { return c.Down == 1 })
}

func (e *env) hub() *live.Hub {
	h := live.NewHub(e.meta, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(e.t.Context())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	e.t.Cleanup(func() { cancel(); <-done })
	return h
}

func TestStream(t *testing.T) {
	e := setup(t)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close) // After the bodies are closed, which it waits for.
	open := func(key string) *http.Response {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/stream?watch=20.1.2.3", nil)
		require.NoError(t, err)
		r.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(r)
		require.NoError(t, err)
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	assert.Equal(t, 401, open("nonsense").StatusCode) //nolint:bodyclose // closed when the test ends
	res := open(e.keys[auth.Viewer])                  //nolint:bodyclose // closed when the test ends
	require.Equal(t, 200, res.StatusCode)
	assert.Equal(t, "text/event-stream", res.Header.Get("Content-Type"))
	in := bufio.NewScanner(res.Body)
	update := func() (u live.Update) {
		for in.Scan() {
			if d, ok := strings.CutPrefix(in.Text(), "data: "); ok {
				require.NoError(t, json.Unmarshal([]byte(d), &u))
				return u
			}
		}
		t.Fatal("the stream ended")
		return u
	}
	go func() { // The hub may not be listening yet.
		for t.Context().Err() == nil {
			_ = e.meta.Notify(t.Context(), `{"topic":"routes","n":7,"k":["20.0.0.0/8"]}`)
			time.Sleep(200 * time.Millisecond)
		}
	}()
	seen := live.Update{}
	for !slices.Contains(seen.Topics, "routes") {
		seen = update()
	}
	assert.Zero(t, seen.Routes%7)
	assert.True(t, seen.Watched)
}

type fakeSource struct{}

func (fakeSource) Info() sources.SourceInfo { return sources.SourceInfo{Name: "fake", Title: "Fake"} }

func (fakeSource) LookupPrefix(_ context.Context, p netip.Prefix) (*sources.PublicPrefix, error) {
	return &sources.PublicPrefix{Prefix: p, Routing: true, Origins: []sources.PublicOrigin{{ASN: 13335}}}, nil
}

func (fakeSource) LookupAS(context.Context, uint32) (*sources.PublicAS, error) {
	return nil, sources.ErrUnknown
}

func TestMonitors(t *testing.T) {
	e := setup(t)
	now := time.Now()
	e.feed.Announce(now, "ipv4-unicast", "", "1.1.1.0/24", testdb.Path("100 13335", 100, 13335))
	limit := map[string]any{"name": "few routes", "enabled": true, "kind": "threshold", "severity": "critical",
		"config": map[string]any{"metric": "routes", "per": "router", "below": 5}}
	assert.Equal(t, 403, e.as(auth.Viewer, "POST", "/monitors", limit).Code)
	w := e.as(auth.Operator, "POST", "/monitors", limit)
	require.Equal(t, 200, w.Code, w.Body.String())
	var m metastore.Monitor
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m))
	assert.Equal(t, 409, e.as(auth.Operator, "POST", "/monitors", limit).Code, "names are unique")
	limit["config"] = map[string]any{"metric": "routes", "per": "router"}
	w = e.as(auth.Operator, "PUT", fmt.Sprintf("/monitors/%d", m.ID), limit)
	assert.Equal(t, 422, w.Code)
	assert.Contains(t, w.Body.String(), "at least one limit")
	limit["config"] = map[string]any{"metric": "updates", "per": "all", "above": 1000}
	assert.Equal(t, 200, e.as(auth.Operator, "PUT", fmt.Sprintf("/monitors/%d", m.ID), limit).Code)
	assert.Len(t, get[page[metastore.Monitor]](e, "/monitors").Items, 1)

	w = e.as(auth.Operator, "POST", "/monitors/measure", map[string]any{"metric": "routes", "per": "router", "query": "origin:13335"})
	assert.Contains(t, w.Body.String(), `"subject":"rr1","value":1`)
	assert.Equal(t, 422, e.as(auth.Operator, "POST", "/monitors/measure", map[string]any{"metric": "routes", "per": "all", "query": "rd:"}).Code)
	require.NoError(t, e.routes.SaveMeasured(t.Context(), m.ID, now.Add(-time.Minute), []routestore.Measured{{Subject: "rr1", Value: 7}}))
	assert.Len(t, get[page[routestore.ValuePoint]](e, fmt.Sprintf("/monitors/%d/values", m.ID)).Items, 1)
	assert.Empty(t, get[page[sources.PublicUpdate]](e, fmt.Sprintf("/monitors/%d/updates", m.ID)).Items)
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", "/monitors/99/updates", nil).Code)
	assert.Equal(t, 204, e.as(auth.Operator, "DELETE", fmt.Sprintf("/monitors/%d", m.ID), nil).Code)
}

func TestOutsideSources(t *testing.T) {
	e := setup(t)
	assert.Empty(t, get[page[sources.SourceAnswer]](e, "/lookup/prefix?resource=1.1.1.1").Items, "everything starts off")
	on := map[string]any{"allow_private": false, "ranges": []string{}, "enabled": []string{"fake"}}
	assert.Equal(t, 403, e.as(auth.Operator, "PUT", "/sources", on).Code, "only administrators decide what leaves")
	require.Equal(t, 204, e.as(auth.Admin, "PUT", "/sources", on).Code)
	assert.Equal(t, sources.Answered, get[page[sources.SourceAnswer]](e, "/lookup/prefix?resource=1.1.1.1").Items[0].State)
	assert.Equal(t, sources.Refused, get[page[sources.SourceAnswer]](e, "/lookup/prefix?resource=10.1.0.0/16").Items[0].State)
	assert.Equal(t, sources.Unknown, get[page[sources.SourceAnswer]](e, "/lookup/as/13335").Items[0].State)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/lookup/prefix?resource=x", nil).Code)
	on["enabled"] = []string{"nope"}
	assert.Equal(t, 422, e.as(auth.Admin, "PUT", "/sources", on).Code)
	on["enabled"], on["ranges"] = []string{"fake"}, []string{"198.18.0.0/15", "8.8.8.8/16"}
	require.Equal(t, 204, e.as(auth.Admin, "PUT", "/sources", on).Code)
	assert.Equal(t, sources.Refused, get[page[sources.SourceAnswer]](e, "/lookup/prefix?resource=1.1.1.1").Items[0].State)
	assert.Contains(t, e.as(auth.Viewer, "GET", "/sources", nil).Body.String(), "8.8.0.0/16")
}

// What is over or was meant to happen can be put away.
func TestTidyingUp(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	require.NoError(t, e.meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	p := &metastore.Peer{Collector: "col-1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: time.Now(), SessionID: 1}
	require.NoError(t, e.meta.PeerUp(ctx, p))
	const one = "/peers?router=rr1&collector=col-1&id=p1"
	assert.Equal(t, 403, e.as(auth.Viewer, "DELETE", one, nil).Code)
	assert.Equal(t, 409, e.as(auth.Operator, "DELETE", one, nil).Code, "it is up")
	require.NoError(t, e.meta.PeerDown(ctx, p, time.Now(), "gone"))
	assert.Equal(t, 422, e.as(auth.Operator, "DELETE", "/peers?router=rr1&id=p1", nil).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "DELETE", "/peers", nil).Code, "never of every router")
	assert.JSONEq(t, `{"removed":1}`, e.as(auth.Operator, "DELETE", one, nil).Body.String())
	assert.Empty(t, get[page[metastore.Peer]](e, "/peers").Items)

	r, err := e.meta.SaveAlertRule(ctx, &metastore.AlertRule{Name: "r", Enabled: true, Source: "anomaly", CreatedBy: "t"})
	require.NoError(t, err)
	require.NoError(t, e.meta.AdvanceAlertRule(ctx, &r, r.Cursor, 3, []metastore.AlertLogEntry{
		{Type: "a", Alike: "1", Title: "1", Time: time.Now()}, {Type: "a", Alike: "2", Title: "2", Time: time.Now()}, {Type: "a", Alike: "3", Title: "3", Time: time.Now()}}, nil))
	log := func() []metastore.AlertLogEntry {
		return get[page[metastore.AlertLogEntry]](e, fmt.Sprintf("/alerts/log?rule=%d", r.ID)).Items
	}
	as := log()
	require.Len(t, as, 3)
	assert.Equal(t, 403, e.as(auth.Viewer, "DELETE", fmt.Sprintf("/alerts/log/%d", as[0].ID), nil).Code)
	assert.Equal(t, 204, e.as(auth.Operator, "DELETE", fmt.Sprintf("/alerts/log/%d", as[0].ID), nil).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "DELETE", "/alerts/log", nil).Code, "say up to which")
	assert.JSONEq(t, `{"cleared":1}`, e.as(auth.Operator, "DELETE", fmt.Sprintf("/alerts/log?rule=%d&until=%d", r.ID, as[2].ID), nil).Body.String())
	assert.Len(t, log(), 1)
	assert.Equal(t, 204, e.as(auth.Operator, "DELETE", fmt.Sprintf("/alerts/rules/%d?clear=true", r.ID), nil).Code)
	assert.Empty(t, log())
}
