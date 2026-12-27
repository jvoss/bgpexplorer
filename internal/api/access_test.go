package api_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// What the operator calls others stays inside, also in the sentences of an answer.
func TestLimitedCallersReadNoCustomerNames(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	now := time.Now()
	const v4 = "ipv4-unicast"
	for i, r := range []string{"rr1", "rr2"} {
		ip := fmt.Sprintf("10.0.0.%d", i+1)
		e.feed.Peer = &pb.Peer{Id: r, Source: "bgp", Router: ip, RouterName: r, Address: ip, Asn: 65000, SessionId: 1}
		first := uint32(65010 + i)
		e.feed.Announce(now.Add(-time.Hour), v4, "", "20.1.0.0/16", testdb.Path(fmt.Sprintf("%d 7777", first), first, 7777))
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: r, Source: "bgp", Router: ip, RouterName: r, Families: []string{}, Since: now, SessionID: 1}))
	}
	for _, x := range []map[string]any{
		{"first": 7777, "name": "OriginSecret"}, {"first": 65010, "last": 65011, "name": "NeighborSecret"},
	} {
		w := e.as(auth.Operator, "POST", "/as-names/own", x)
		require.Less(t, w.Code, 300, w.Body.String())
	}
	w := e.as(auth.Admin, "POST", "/access-rules", map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{},
		"role": "limited", "global": true, "private": false, "vrfs": []int{}, "search": true, "history": true, "ranges": []string{}})
	require.Equal(t, 200, w.Code, w.Body.String())
	for _, path := range []string{"/routes/routers?address=20.1.2.3", "/routes/router?address=20.1.2.3&router=rr1", "/routes/compare?address=20.1.2.3&router=rr1&with=rr2"} {
		inside := e.as(auth.Viewer, "GET", path, nil)
		assert.Equal(t, 200, inside.Code, inside.Body.String())
		g := e.do(&req{method: "GET", path: "/api/v1" + path})
		assert.Equal(t, 200, g.Code, g.Body.String())
		assert.NotContains(t, g.Body.String(), "Secret", path)
	}
	assert.Contains(t, e.as(auth.Viewer, "GET", "/routes/routers?address=20.1.2.3", nil).Body.String(), "OriginSecret", "people with full access read it")
}

// Whether a place exists is nothing that a customer learns by asking.
func TestLimitedCallersCannotProbeLocations(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	now := time.Now()
	e.feed.Announce(now.Add(-time.Hour), "vpnv4", "65000:66", "20.66.0.0/16", testdb.Targets("65000:66"))
	require.NoError(t, e.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "MINE", Import: []string{"65000:66"}, Export: []string{}}}))
	e.peer("rr9", "10.0.0.9", "SecretSite", nil)
	vs, err := e.meta.VRFs(t.Context())
	require.NoError(t, err)
	w := e.as(auth.Admin, "POST", "/access-rules", map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{},
		"role": "limited", "global": false, "private": true, "vrfs": []int64{vs[0].ID}, "search": false, "history": false, "ranges": []string{}})
	require.Equal(t, 200, w.Code, w.Body.String())
	ask := func(place string) (int, string) {
		w := e.do(&req{method: "GET", path: "/api/v1/routes/routers?address=20.66.0.1&vrf=MINE&location=" + place})
		return w.Code, w.Body.String()
	}
	there, a := ask("SecretSite")
	nowhere, b := ask("Nowhere")
	assert.Equal(t, 422, nowhere, b)
	assert.Equal(t, nowhere, there)
	assert.Equal(t, b, a)
}

func TestPublicView(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	now := time.Now()
	const v4 = "ipv4-unicast"
	e.feed.Announce(now.Add(-time.Hour), v4, "", "20.1.0.0/16", testdb.Path("65001 7777", 65001, 7777), func(_ *pb.Route, a *pb.Attributes) {
		a.Communities, a.LargeCommunities = []string{"65000:77", "no-export"}, []string{"65000:1:77"}
	})
	e.feed.Announce(now.Add(-time.Hour), v4, "", "30.0.0.0/8")
	e.feed.Announce(now.Add(-time.Hour), v4, "", "0.0.0.0/0")
	e.feed.Announce(now.Add(-time.Hour), v4, "", "10.66.0.0/16")
	e.feed.Announce(now.Add(-time.Hour), "ipv6-unicast", "", "2001:db8:20::/48")
	e.feed.Announce(now.Add(-time.Hour), "ipv6-unicast", "", "fd66::/48")
	e.feed.Announce(now.Add(-time.Hour), "vpnv4", "65000:66", "20.66.0.0/16", testdb.Targets("65000:66"))
	// A VRF that a router reports over BMP looks like the global table.
	global := e.feed.Peer
	e.feed.Peer = &pb.Peer{Id: "p9", Source: "bmp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.9", Asn: 65000, SessionId: 1, Rib: "loc-rib", Distinguisher: "65000:66"}
	e.feed.Announce(now.Add(-time.Hour), v4, "", "20.67.0.0/16")
	e.feed.Peer = global
	require.NoError(t, e.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "SECRET", Import: []string{"65000:66"}, Export: []string{}}}))
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: now, SessionID: 1}))

	ask := func(path string) (int, string) {
		w := e.do(&req{method: "GET", path: "/api/v1" + path})
		return w.Code, w.Body.String()
	}
	id := 0
	set := func(v map[string]any) {
		for k, x := range map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{}, "role": "limited", "global": true, "private": false, "vrfs": []int{}} {
			if _, ok := v[k]; !ok {
				v[k] = x
			}
		}
		method, path := "POST", "/access-rules"
		if id > 0 {
			method, path = "PUT", fmt.Sprintf("/access-rules/%d", id)
		}
		w := e.as(auth.Admin, method, path, v)
		require.Equal(t, 200, w.Code, w.Body.String())
		var r struct{ ID int }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r))
		id = r.ID
	}
	code, _ := ask("/routes/routers?address=20.1.2.3")
	assert.Equal(t, 401, code, "closed until somebody opens it")
	_, body := ask("/auth/options")
	assert.JSONEq(t, `{"password":true,"public":false}`, body)
	assert.Equal(t, 403, e.as(auth.Operator, "GET", "/access-rules", nil).Code)

	set(map[string]any{"enabled": true, "search": false, "history": false, "ranges": []string{}})
	_, body = ask("/auth/me")
	assert.Contains(t, body, `"role":"guest"`)
	code, body = ask("/routes/routers?address=20.1.2.3")
	assert.Equal(t, 200, code, body)
	assert.Contains(t, body, "20.1.0.0/16")
	for path, want := range map[string]int{
		"/routes/destinations": 401, "/routes/history": 401, "/routes/routers?address=20.1.2.3&at=2026-01-01T00:00:00Z": 401,
		"/routes/routers?address=10.66.0.1": 403, "/routes/routers?address=::ffff:10.66.0.1": 403, "/routes/routers?address=fd66::1": 403,
		"/routes/routers?address=20.66.0.1&vrf=SECRET": 403, "/routes/router?address=20.66.0.1&vrf=SECRET&router=rr1": 403,
	} {
		code, body = ask(path)
		assert.Equal(t, want, code, "%s: %s", path, body)
	}

	set(map[string]any{"enabled": true, "search": true, "history": true, "communities": true, "ranges": []string{}})
	// Whatever a guest asks, nothing internal comes back.
	from := now.Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	for _, path := range []string{
		"/routes/destinations", "/routes/destinations?q=within:10.0.0.0/8", "/routes/destinations?q=within:0.0.0.0/0", "/routes/destinations?q=within:::/0", "/routes/destinations?q=table:vpn",
		"/routes/destinations?q=rt:65000:66", "/routes/destinations?q=rd:65000:66", "/routes/destinations?q=nlri:10.66.0.0/16", "/routes/destinations?family=vpnv4", "/routes/destinations?q=vrf:SECRET",
		"/routes/destinations?q=router:10.0.0.9", "/routes/history?from=" + from, "/routes/history?nlri=10.66.0.0/16&from=" + from, "/routes/history?nlri=20.66.0.0/16&rd=65000:66&from=" + from,
		"/routes/history?marks=5&nlri=20.67.0.0/16&from=" + from, "/routes/routers?family=vpnv4&nlri=20.66.0.0/16&rd=65000:66", "/routes/routers?family=ipv4-unicast&nlri=10.66.0.0/16",
		"/routes/router?family=ipv4-unicast&nlri=20.67.0.0/16&router=rr1", "/routes/routers?address=20.67.0.1", "/routes/destinations?at=" + from,
	} {
		_, body = ask(path)
		for _, secret := range []string{"10.66.", "20.66.", "20.67.", "fd66", "65000:66", "SECRET is"} {
			assert.NotContains(t, body, secret, path)
		}
	}
	var n struct{ Paths int }
	_, body = ask("/routes/count")
	require.NoError(t, json.Unmarshal([]byte(body), &n))
	assert.Equal(t, 4, n.Paths)
	_, body = ask("/routes/destinations")
	for _, want := range []string{"20.1.0.0/16", "0.0.0.0/0", "2001:db8:20::/48"} {
		assert.Contains(t, body, want)
	}
	assert.NotContains(t, body, `"vrf_count":1`, "a guest without VRFs learns of none")

	// Only what is on the list opens, and nothing that writes.
	_, doc := ask("/openapi.json")
	var spec struct {
		Paths map[string]map[string]struct{ OperationID string }
	}
	require.NoError(t, json.Unmarshal([]byte(doc), &spec))
	open, host := []string{}, 0
	for path, ops := range spec.Paths {
		for method, op := range ops {
			host++ // Of its own, or the limit on requests would answer.
			if op.OperationID == "stream" {
				continue // It would not end.
			}
			p := strings.ReplaceAll(strings.ReplaceAll(path, "{id}", "1"), "{by}", "vni")
			if w := e.do(&req{method: strings.ToUpper(method), path: p, from: fmt.Sprintf("192.0.2.%d", host)}); w.Code != 401 {
				require.NotEqual(t, 429, w.Code, "it says nothing about access")
				open = append(open, op.OperationID)
			}
		}
	}
	assert.ElementsMatch(t, []string{"login", "logout", "auth-options", "theme", "me", "as-names", "suggest", "router-views", "router-view", "compare-routers", "communities", "search-destinations", "count-routes", "route-history"}, open)
	// The API reference shows a guest exactly these, and the way to stay current.
	operations := func() []string {
		_, body := ask("/auth/me")
		var m struct{ Operations []string }
		require.NoError(t, json.Unmarshal([]byte(body), &m))
		assert.IsIncreasing(t, m.Operations)
		return m.Operations
	}
	offered := operations()
	assert.Contains(t, offered, "stream")
	unlisted := func(id string) bool { return slices.Contains([]string{"login", "auth-options", "theme", "stream"}, id) }
	assert.ElementsMatch(t, slices.DeleteFunc(open, unlisted), slices.DeleteFunc(slices.Clone(offered), unlisted))
	set(map[string]any{"enabled": true, "search": false, "history": false, "communities": false, "ranges": []string{}})
	for _, id := range []string{"search-destinations", "count-routes", "route-history", "communities", "own-keys"} {
		assert.NotContains(t, operations(), id)
	}
	assert.NotContains(t, e.as(auth.Admin, "GET", "/auth/me", nil).Body.String(), "operations", "administrators may call everything")

	set(map[string]any{"enabled": true, "search": true, "history": true, "ranges": []string{"20.0.0.0/8"}})
	_, body = ask("/routes/destinations")
	assert.Contains(t, body, "20.1.0.0/16")
	assert.NotContains(t, body, "30.0.0.0/8")
	code, _ = ask("/routes/routers?address=30.0.0.1")
	assert.Equal(t, 403, code)
	// IPv4 is stored as mapped IPv6, but ::/0 opens no IPv4.
	set(map[string]any{"enabled": true, "search": true, "history": true, "ranges": []string{"20.0.0.0/8", "::/0"}})
	_, body = ask("/routes/destinations")
	assert.Contains(t, body, "20.1.0.0/16")
	assert.Contains(t, body, "2001:db8:20::/48")
	assert.NotContains(t, body, "30.0.0.0/8")
	_, body = ask("/routes/routers?family=ipv4-unicast&nlri=30.0.0.0/8")
	assert.NotContains(t, body, `"basis":"advertised"`)
	assert.NotContains(t, e.as(auth.Viewer, "GET", "/routes/destinations?q=within:::/0", nil).Body.String(), "30.0.0.0/8")

	// Names that the operator gave to others stay inside.
	require.NoError(t, e.meta.SaveASRanges(t.Context(), []metastore.ASRange{{First: 64512, Last: 64512, Name: "ACME Bank", Description: "contract 4711"}, {First: 65000, Last: 65000, Name: "Example Net", Description: "core", Ours: true}}, false))
	_, body = ask("/as-names?asn=64512,65000")
	for _, secret := range []string{"ACME", "4711", "core"} {
		assert.NotContains(t, body, secret)
	}
	assert.Contains(t, body, "Example Net")

	// So does what communities mean, until the rule opens it.
	for pattern, text := range map[string]string{"65000:7x": "Customer ACME, city $0", "65000:1:77": "Premium of ACME"} {
		require.Equal(t, 204, e.as(auth.Operator, "POST", "/communities/own", map[string]any{"pattern": pattern, "text": text}).Code)
	}
	paths := []string{"/routes/routers?address=20.1.2.3", "/routes/router?address=20.1.2.3&router=rr1"}
	for _, open := range []bool{false, true} {
		set(map[string]any{"search": true, "history": true, "communities": open, "ranges": []string{}})
		_, body = ask("/auth/me")
		assert.Contains(t, body, fmt.Sprintf(`"communities":%t`, open))
		code, body = ask("/communities?community=65000:77")
		assert.Equal(t, map[bool]int{false: 401, true: 200}[open], code, body)
		code, _ = ask("/communities/own")
		assert.Equal(t, 401, code, "the whole list stays inside")
		for _, path := range paths {
			_, body = ask(path)
			assert.Contains(t, body, `"no-export":"Must not leave this AS or confederation"`, path)
			for _, text := range []string{`"65000:77":"Customer ACME, city 7"`, `"65000:1:77":"Premium of ACME"`} {
				assert.Equal(t, open, strings.Contains(body, text), "%s: %s", path, text)
			}
			assert.Contains(t, e.as(auth.Viewer, "GET", path, nil).Body.String(), "Premium of ACME")
		}
	}

	set(map[string]any{"private": true, "search": true, "history": false, "ranges": []string{}})
	_, body = ask("/routes/destinations")
	assert.Contains(t, body, "10.66.0.0/16", "private addresses can be opened")
	assert.NotContains(t, body, "20.67.0.0/16")
	for name, v := range map[string]map[string]any{
		"mapped range": {"ranges": []string{"::ffff:1.0.0.0/104"}}, "guests with a role": {"role": "viewer"}, "guests and groups": {"groups": []string{"a"}},
		"nobody": {"guests": false}, "nothing": {"global": false},
	} {
		full := map[string]any{"name": name, "enabled": true, "guests": true, "groups": []string{}, "role": "limited", "global": true, "private": false, "vrfs": []int{}, "search": true, "history": true, "ranges": []string{}}
		for k, x := range v {
			full[k] = x
		}
		assert.Equal(t, 422, e.as(auth.Admin, "POST", "/access-rules", full).Code, name)
	}
	// Credentials that do not work are an error, not a guest.
	assert.Equal(t, 401, e.do(&req{method: "GET", path: "/api/v1/auth/me", header: map[string]string{"Authorization": "Bearer nonsense"}}).Code)
}

func TestProxyAuth(t *testing.T) {
	e := setup(t)
	as := func(from, method, path string, h map[string]string) int {
		return e.do(&req{method: method, path: "/api/v1" + path, from: from, header: h}).Code
	}
	h := map[string]string{"X-Remote-User": "ada", "X-Remote-Groups": "net-admins"}
	assert.Equal(t, 200, as("10.8.0.1", "GET", "/users", h))
	assert.Equal(t, 401, as("10.8.0.2", "GET", "/users", h), "only the proxy may name people")
	assert.Equal(t, 401, as("10.9.0.1", "GET", "/users", map[string]string{"X-Remote-User": "ada", "X-Remote-Groups": "net-admins", "X-Forwarded-For": "10.8.0.1"}))
	h["X-Remote-Groups"] = "noc"
	assert.Equal(t, 403, as("10.8.0.1", "GET", "/users", h))
	h["X-Remote-Groups"] = "sales"
	assert.Equal(t, 401, as("10.8.0.1", "GET", "/peers", h))
	h["X-Remote-Groups"], h["Sec-Fetch-Site"] = "net-admins", "cross-site"
	assert.Equal(t, 403, as("10.8.0.1", "DELETE", "/monitors/1", h), "other sites cannot use the proxy's session")
}

func TestSSOAccounts(t *testing.T) {
	e := setup(t)
	svc := auth.New(e.meta)
	_, _, err := svc.LoginSSO(t.Context(), "idp\n1", "admin", "viewer", nil)
	require.ErrorIs(t, err, metastore.ErrConflict, "the provider cannot take over a local account")
	u, token, err := svc.LoginSSO(t.Context(), "idp\n1", "ada", "viewer", []string{"noc"})
	require.NoError(t, err)
	assert.True(t, u.SSO)
	p, err := svc.Session(t.Context(), token)
	require.NoError(t, err)
	assert.Equal(t, "sso", p.Via)
	u, _, err = svc.LoginSSO(t.Context(), "idp\n1", "ada.l", "operator", []string{"noc", "lab"})
	require.NoError(t, err)
	assert.Equal(t, "operator", u.Role, "the provider decides at each sign-in")
	for _, pw := range []string{"", password} {
		_, _, err = svc.Login(t.Context(), "ada.l", pw)
		require.ErrorIs(t, err, auth.ErrDenied)
	}
	require.NoError(t, e.meta.UpdateUser(t.Context(), u.ID, "operator", true))
	_, _, err = svc.LoginSSO(t.Context(), "idp\n1", "ada.l", "operator", []string{"noc", "lab"})
	require.ErrorIs(t, err, auth.ErrDenied)
	assert.Equal(t, 404, e.do(&req{method: "GET", path: "/api/v1/auth/sso/start"}).Code)
	assert.Equal(t, 404, e.do(&req{method: "GET", path: "/api/v1/auth/sso/callback?code=x&state=y"}).Code)
}

// Groups of an identity provider can be limited to what is theirs.
func TestGroupAccess(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	e.feed.Announce(at, "ipv4-unicast", "", "20.1.0.0/16")
	e.feed.Announce(at, "vpnv4", "65000:1", "10.1.0.0/16", testdb.Targets("65000:1"))
	e.feed.Announce(at, "vpnv4", "65000:2", "10.2.0.0/16", testdb.Targets("65000:2"))
	e.feed.Announce(at, "vpnv4", "65000:3", "10.1.3.0/24", testdb.Targets("65000:1", "65000:2"))
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: at, SessionID: 1}))
	require.NoError(t, e.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "ACME", Customer: "Acme Corp", Import: []string{"65000:1"}, Export: []string{}}, {Name: "OTHER", Customer: "Rival", Import: []string{"65000:2"}, Export: []string{}}}))
	acme, err := e.meta.VRFByName(t.Context(), "ACME")
	require.NoError(t, err)
	rule := func(name, role string, groups []string, vrfs []int64) metastore.AccessRule {
		r, err := e.meta.SaveAccessRule(t.Context(), &metastore.AccessRule{Name: name, Enabled: true, Groups: groups, Role: role, VRFs: vrfs, Search: true, UpdatedBy: "t"})
		require.NoError(t, err)
		return r
	}
	customer := rule("customer", "limited", []string{"acme"}, []int64{acme.ID})
	rule("engineers", "operator", []string{"eng"}, nil)

	svc := auth.New(e.meta)
	_, token, err := svc.LoginSSO(t.Context(), "idp\n7", "wile", "limited", []string{"acme"})
	require.NoError(t, err)
	ask := func(path string) (int, string) {
		w := e.do(&req{method: "GET", path: "/api/v1" + path, header: map[string]string{"Cookie": "__Host-bgpx_session=" + token}})
		return w.Code, w.Body.String()
	}
	_, body := ask("/auth/me")
	assert.JSONEq(t, `{"name":"wile","role":"limited","via":"sso","limits":{"global":false,"vrfs":["ACME"],"search":true,"history":false,"communities":false,"rate":false},
		"operations":["as-names","compare-routers","count-routes","create-own-key","logout","me","own-keys","revoke-own-key","router-view","router-views","search-destinations","stream","suggest"]}`, body)
	for _, path := range []string{"/routes/destinations", "/routes/destinations?q=within:10.0.0.0/8", "/routes/destinations?q=vrf:ACME", "/routes/routers?address=10.1.0.1&vrf=acme"} {
		code, body := ask(path)
		assert.Equal(t, 200, code, body)
		assert.Contains(t, body, "10.1.0.0/16", path)
		assert.NotContains(t, body, "10.2.0.0", path)
		assert.NotContains(t, body, "20.1.0.0", path)
	}
	for path, want := range map[string]int{"/routes/routers?address=10.2.0.1&vrf=OTHER": 403, "/routes/routers?address=20.1.0.1": 403, "/routes/routers?family=ipv4-unicast&nlri=x": 403, "/routes/destinations?q=vrf:OTHER": 422,
		"/vrfs": 403, "/peers": 403, "/anomalies": 403, "/routes/history": 403, "/analytics/egress?family=ipv4-unicast": 403, "/routes/detail?family=vpnv4&nlri=10.2.0.0/16": 403} {
		code, body := ask(path)
		assert.Equal(t, want, code, "%s: %s", path, body)
	}

	_, body = ask("/routes/routers?family=vpnv4&nlri=10.2.0.0/16&rd=65000:2")
	assert.NotContains(t, body, "rr1", "routers without a route of the customer")

	// A route can be in VRFs of several customers. Each learns only of their own.
	for _, path := range []string{"/routes/destinations?q=vrf:ACME", "/routes/routers?family=vpnv4&nlri=10.1.3.0/24&rd=65000:3", "/routes/routers?address=10.1.3.1&vrf=ACME"} {
		_, body = ask(path)
		assert.Contains(t, body, "10.1.3.0/24", path)
		assert.Contains(t, body, "ACME", path)
		assert.Contains(t, body, `"vrf_count":1`, path)
		assert.NotContains(t, body, `"vrf_count":2`, path)
		for _, secret := range []string{"OTHER", "Rival", "Acme Corp"} {
			assert.NotContains(t, body, secret, path)
		}
	}
	assert.Contains(t, e.as(auth.Viewer, "GET", "/routes/destinations?q=10.1.3.0/24", nil).Body.String(), `"vrfs":["ACME","OTHER"],"vrf_count":2`)

	// A change of the rules counts at once.
	customer.Groups = []string{"nobody"}
	_, err = e.meta.SaveAccessRule(t.Context(), &customer)
	require.NoError(t, err)
	code, _ := ask("/auth/me")
	assert.Equal(t, 401, code)
	rule("all", "viewer", []string{"*"}, nil)
	code, _ = ask("/peers")
	assert.Equal(t, 200, code)
	assert.Contains(t, e.as(auth.Admin, "GET", "/groups?q=ac", nil).Body.String(), "acme")
	assert.Equal(t, 204, e.as(auth.Admin, "DELETE", fmt.Sprintf("/access-rules/%d", customer.ID), nil).Code)
	assert.Equal(t, 404, e.as(auth.Admin, "DELETE", fmt.Sprintf("/access-rules/%d", customer.ID), nil).Code)
}

// Nobody claims to know about routers that nobody watches, or that were not
// there at the time.
func TestAnswersKnowTheirLimits(t *testing.T) {
	e := setup(t)
	now := time.Now()
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	e.feed.Announce(now.Add(-26*time.Hour), "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("3356 {100,200}", 3356), func(_ *pb.Route, a *pb.Attributes) { a.OriginAs = 0 })
	peer := func(id, router string, since time.Time) *metastore.Peer {
		return &metastore.Peer{Collector: "col-1", ID: id, Source: "bgp", Router: router, RouterName: id, Families: []string{}, Since: since, SessionID: 1}
	}
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: now.Add(-48 * time.Hour), SessionID: 1}))
	require.NoError(t, e.meta.PeerUp(t.Context(), peer("new", "10.0.0.8", now.Add(-time.Minute))))
	require.NoError(t, e.meta.PeerUp(t.Context(), peer("gone", "10.0.0.9", now.Add(-20*time.Hour))))
	require.NoError(t, e.meta.PeerDown(t.Context(), peer("gone", "10.0.0.9", now), now.Add(-time.Hour), "gone"))
	type fleet struct {
		Routers []struct {
			Router string
			Up     bool
		}
		Answer struct{ Points []struct{ Text string } }
	}
	ask := func(at time.Time) (map[string]bool, string) {
		path := "/routes/routers?address=20.1.2.3"
		if !at.IsZero() {
			path += "&at=" + at.UTC().Format(time.RFC3339)
		}
		f := get[fleet](e, path)
		up := map[string]bool{}
		for _, r := range f.Routers {
			up[r.Router] = r.Up
		}
		return up, fmt.Sprint(f.Answer.Points)
	}
	up, text := ask(time.Time{})
	assert.Equal(t, map[string]bool{"rr1": true, "new": true, "gone": false}, up)
	assert.Contains(t, text, "Stable: no change since")
	assert.Contains(t, text, "Its AS path ends in a set")
	assert.NotContains(t, text, "inside your network")
	up, _ = ask(now.Add(-12 * time.Hour))
	assert.Equal(t, map[string]bool{"rr1": true, "gone": true}, up, "as it was then")

	require.NoError(t, e.meta.CollectorOffline(t.Context(), "col-1", ""))
	up, text = ask(time.Time{})
	assert.False(t, up["rr1"])
	assert.NotContains(t, text, "Stable")
}

func TestKeysAfterNewPassword(t *testing.T) {
	e := setup(t)
	bob, err := e.meta.UserByName(t.Context(), "viewer")
	require.NoError(t, err)
	mine := map[string]string{"Cookie": e.login("viewer", password)}
	w := e.do(&req{method: "POST", path: "/api/v1/auth/keys", header: mine, body: map[string]any{"name": "laptop", "role": "viewer", "expires_in_days": 30}})
	require.Equal(t, 200, w.Code, w.Body.String())
	var made struct{ Secret string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
	works := func() int {
		return e.do(&req{method: "GET", path: "/api/v1/auth/me", header: map[string]string{"Authorization": "Bearer " + made.Secret}}).Code
	}
	path := fmt.Sprintf("/users/%d/password", bob.ID)
	require.Equal(t, 204, e.as(auth.Admin, "PUT", path, map[string]any{"password": "another long password"}).Code)
	assert.Equal(t, 200, works())
	require.Equal(t, 204, e.as(auth.Admin, "PUT", path, map[string]any{"password": "yet another long one", "revoke_keys": true}).Code)
	assert.Equal(t, 401, works())
}

// A personal key does what its owner may do at the moment, and no more.
func TestPersonalKeys(t *testing.T) {
	e := setup(t)
	svc := auth.New(e.meta)
	rule := metastore.AccessRule{Name: "ops", Enabled: true, Groups: []string{"ops"}, Role: "admin", UpdatedBy: "t"}
	rule, err := e.meta.SaveAccessRule(t.Context(), &rule)
	require.NoError(t, err)
	u, token, err := svc.LoginSSO(t.Context(), "idp\n1", "ada", "admin", []string{"ops"})
	require.NoError(t, err)
	browser := map[string]string{"Cookie": "__Host-bgpx_session=" + token}
	ask := func(h map[string]string, method, path string, body any) (int, string) {
		w := e.do(&req{method: method, path: "/api/v1" + path, header: h, body: body})
		return w.Code, w.Body.String()
	}
	create := func(role string) map[string]string {
		code, body := ask(browser, "POST", "/auth/keys", map[string]any{"name": "laptop", "role": role, "expires_in_days": 30})
		require.Equal(t, 200, code, body)
		var made struct{ Secret string }
		require.NoError(t, json.Unmarshal([]byte(body), &made))
		return map[string]string{"Authorization": "Bearer " + made.Secret}
	}
	code, _ := ask(browser, "POST", "/auth/keys", map[string]any{"name": "x", "role": "viewer", "expires_in_days": 0})
	assert.Equal(t, 422, code, "keys must expire unless the server says otherwise")
	operator, reader := create("operator"), create("viewer")
	for _, c := range []struct {
		h    map[string]string
		path string
		want int
	}{{operator, "/peers", 200}, {operator, "/users", 403}, {reader, "/peers", 200}, {browser, "/users", 200}} {
		code, body := ask(c.h, "GET", c.path, nil)
		assert.Equal(t, c.want, code, body)
	}
	_, body := ask(operator, "GET", "/auth/me", nil)
	assert.JSONEq(t, `{"name":"ada","role":"operator","via":"key"}`, body)
	_, body = ask(reader, "GET", "/auth/me", nil)
	assert.JSONEq(t, `{"name":"ada","role":"viewer","via":"key"}`, body)
	code, _ = ask(operator, "POST", "/auth/keys", map[string]any{"name": "x", "role": "viewer", "expires_in_days": 1})
	assert.Equal(t, 403, code, "a key cannot make keys")

	// The key follows its owner, also down to limited access.
	rule.Role, rule.Global = "limited", true
	rule, err = e.meta.SaveAccessRule(t.Context(), &rule)
	require.NoError(t, err)
	code, _ = ask(operator, "GET", "/peers", nil)
	assert.Equal(t, 403, code)
	_, body = ask(operator, "GET", "/auth/me", nil)
	assert.Contains(t, body, `"role":"limited"`)
	code, body = ask(browser, "GET", "/auth/keys", nil)
	assert.Equal(t, 200, code, "limited accounts have keys too")
	var own struct {
		Items   []struct{ ID int64 }
		Allowed bool
	}
	require.NoError(t, json.Unmarshal([]byte(body), &own))
	assert.True(t, own.Allowed)
	require.Len(t, own.Items, 2)
	bob, err := e.meta.UserByName(t.Context(), "viewer")
	require.NoError(t, err)
	require.ErrorIs(t, e.meta.RevokePersonalKey(t.Context(), bob.ID, own.Items[0].ID), metastore.ErrNotFound, "only the owner")
	code, _ = ask(reader, "DELETE", fmt.Sprintf("/auth/keys/%d", own.Items[0].ID), nil)
	assert.Equal(t, 403, code, "a key cannot stop the others")
	code, _ = ask(browser, "DELETE", fmt.Sprintf("/auth/keys/%d", own.Items[0].ID), nil)
	assert.Equal(t, 204, code)
	code, _ = ask(reader, "GET", "/auth/me", nil)
	assert.Equal(t, 401, code)
	for i := 1; i < 20; i++ {
		create("viewer")
	}
	code, _ = ask(browser, "POST", "/auth/keys", map[string]any{"name": "x", "role": "viewer", "expires_in_days": 1})
	assert.Equal(t, 409, code)
	require.NoError(t, e.meta.UpdateUser(t.Context(), u.ID, "limited", true))
	code, _ = ask(operator, "GET", "/auth/me", nil)
	assert.Equal(t, 401, code, "a disabled account takes its keys along")
	require.NoError(t, e.meta.UpdateUser(t.Context(), u.ID, "limited", false))

	// Who no longer signs in may have left the company.
	late := auth.New(e.meta)
	late.KeysPauseAfter = time.Nanosecond
	_, err = late.Key(t.Context(), strings.TrimPrefix(operator["Authorization"], "Bearer "))
	require.ErrorIs(t, err, metastore.ErrNotFound)
	code, _ = ask(nil, "GET", "/auth/keys", nil)
	assert.Equal(t, 401, code)
}
