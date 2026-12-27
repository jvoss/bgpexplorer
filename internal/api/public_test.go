package api_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// A router can keep the internet in a VRF. Guests see it once an administrator
// says so, and still nothing of the other VRFs.
func TestGuestsSeePublicVRFs(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	for id, v := range map[string]struct{ rd, name string }{"p5": {"0:5", "INET"}, "p6": {"0:6", "MGMT"}, "p7": {"0:7", ""}} {
		e.feed.Peer = &pb.Peer{Id: id, Source: "bmp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1", Asn: 65000, SessionId: 1, Rib: "loc-rib", Distinguisher: v.rd}
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: id, Source: "bmp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1",
			VRFRD: v.rd, VRFName: v.name, RIB: "loc-rib", Families: []string{}, Since: at, SessionID: 1}))
		if v.name == "INET" {
			e.feed.Announce(at, "ipv4-unicast", "", "1.1.1.0/24", testdb.Path("65001 13335", 65001, 13335))
			e.feed.Announce(at, "ipv4-unicast", "", "10.50.0.0/24")
		} else {
			e.feed.Announce(at, "ipv4-unicast", "", "1.1.0.0/16", testdb.Path("64999", 64999))
			e.feed.Announce(at, "ipv4-unicast", "", "20.99.0.0/16", testdb.Path("64999", 64999))
		}
	}
	rule := map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{}, "role": "limited", "global": true, "private": false,
		"vrfs": []int{}, "search": true, "history": true, "ranges": []string{}}
	w := e.as(auth.Admin, "POST", "/access-rules", rule)
	require.Equal(t, 200, w.Code, w.Body.String())
	var made struct{ ID json.Number }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
	ask := func(path string) (int, string) {
		w := e.do(&req{method: "GET", path: "/api/v1" + path})
		return w.Code, w.Body.String()
	}
	open := func(name string, guests bool) int {
		return e.as(auth.Admin, "PUT", "/reported-vrfs", map[string]any{"name": name, "guests": guests}).Code
	}

	_, body := ask("/routes/destinations")
	assert.NotContains(t, body, "1.1.1.0/24", "closed until somebody opens it")
	assert.JSONEq(t, `{"items":[{"name":"0:7 on rr1","routers":1,"up":1,"guests":false,"nameless":true},{"name":"INET","routers":1,"up":1,"guests":false,"nameless":false},{"name":"MGMT","routers":1,"up":1,"guests":false,"nameless":false}],"total":3}`,
		e.as(auth.Viewer, "GET", "/reported-vrfs", nil).Body.String())
	assert.Equal(t, http.StatusForbidden, e.as(auth.Operator, "PUT", "/reported-vrfs", map[string]any{"name": "INET", "guests": true}).Code, "it decides what the public sees")
	assert.Equal(t, 404, open("nothing", true))
	assert.Equal(t, 404, open("0:7 on rr1", true), "the number can mean another VRF tomorrow")
	require.Equal(t, 204, open("inet", true), "names have no case")

	code, body := ask("/routes/routers?address=1.1.1.1")
	assert.Equal(t, 200, code, body)
	assert.Contains(t, body, "1.1.1.0/24", "nobody has to know the name of the VRF")
	assert.Contains(t, body, `"table":"INET"`)
	_, body = ask("/auth/me")
	assert.Contains(t, body, `"vrfs":["INET"]`)
	code, body = ask("/routes/routers?address=1.1.1.1&vrf=INET")
	assert.Equal(t, 200, code, body)
	assert.Contains(t, body, "1.1.1.0/24")
	for _, path := range []string{"/routes/destinations", "/routes/destinations?q=vrf:INET", "/routes/history?nlri=1.1.1.0/24&from=" + at.Add(-time.Hour).UTC().Format(time.RFC3339)} {
		_, body = ask(path)
		assert.Contains(t, body, "1.1.1.0/24", path)
	}
	for path, want := range map[string]int{
		"/routes/destinations": 200, "/routes/destinations?q=within:0.0.0.0/0": 200, "/routes/destinations?q=vrf:MGMT": 422, "/routes/destinations?q=rd:0:6": 200,
		"/routes/routers?address=20.99.0.1": 200, "/routes/routers?address=1.1.2.1": 200, "/routes/routers?address=20.99.0.1&vrf=MGMT": 403,
		"/routes/routers?family=ipv4-unicast&nlri=20.99.0.0/16": 200, "/reported-vrfs": 401, "/routes/routers?address=10.50.0.1": 403,
	} {
		code, body = ask(path)
		assert.Equal(t, want, code, "%s: %s", path, body)
		for _, secret := range []string{"MGMT\"", "64999", "1.1.0.0/16", `"nlri":"20.99.0.0/16","`, "10.50.0.0/24"} {
			assert.NotContains(t, body, secret, path)
		}
	}

	// The ranges of the rule count here too.
	rule["ranges"] = []string{"20.0.0.0/8"}
	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/access-rules/"+made.ID.String(), rule).Code)
	_, body = ask("/routes/destinations")
	assert.NotContains(t, body, "1.1.1.0/24")
	code, _ = ask("/routes/routers?address=1.1.1.1")
	assert.Equal(t, 403, code)
	rule["ranges"] = []string{}
	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/access-rules/"+made.ID.String(), rule).Code)

	// It counts at once, and in the audit log.
	require.Equal(t, 204, open("INET", false))
	_, body = ask("/routes/destinations")
	assert.NotContains(t, body, "1.1.1.0/24")
	assert.Contains(t, e.as(auth.Admin, "GET", "/audit", nil).Body.String(), "reported-vrf.guests")
}

// A VRF that a router does not have any more can go, and does not come back open.
func TestRemoveReportedVRF(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	peers := map[string]*metastore.Peer{}
	for _, id := range []string{"r1", "r2"} {
		peers[id] = &metastore.Peer{Collector: "col-1", ID: id, Source: "bmp", Router: "10.0.0." + id[1:], RouterName: id, Address: "10.0.0." + id[1:],
			VRFRD: "0:5", VRFName: "OLD", RIB: "loc-rib", Families: []string{}, Since: at, SessionID: 1}
		require.NoError(t, e.meta.PeerUp(t.Context(), peers[id]))
	}
	list := func() string { return e.as(auth.Viewer, "GET", "/reported-vrfs", nil).Body.String() }
	remove := func(r auth.Role) int { return e.as(r, "DELETE", "/reported-vrfs?name=old", nil).Code }
	require.Equal(t, 204, e.as(auth.Admin, "PUT", "/reported-vrfs", map[string]any{"name": "OLD", "guests": true}).Code)
	assert.Equal(t, 403, remove(auth.Viewer))
	assert.Equal(t, 409, remove(auth.Operator), "both routers have it")

	require.NoError(t, e.meta.PeerDown(t.Context(), peers["r1"], time.Now(), "gone"))
	assert.Contains(t, list(), `"routers":2,"up":1,"guests":true`)
	assert.Equal(t, 200, remove(auth.Operator))
	assert.Contains(t, list(), `"routers":1,"up":1,"guests":true`, "the other router still has it")

	require.NoError(t, e.meta.PeerDown(t.Context(), peers["r2"], time.Now(), "gone"))
	assert.Equal(t, 200, remove(auth.Operator))
	assert.JSONEq(t, `{"items":[],"total":0}`, list())
	peers["r1"].SessionID = 2
	require.NoError(t, e.meta.PeerUp(t.Context(), peers["r1"]))
	assert.Contains(t, list(), `"routers":1,"up":1,"guests":false`, "it comes back closed")
}

// Guests learn how much moves in the tables that are open, but no page of theirs
// loads again each second for it.
func TestGuestsSeeTheRate(t *testing.T) {
	e := setup(t)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	follow := func(ranges []string) func() live.Update {
		old, err := e.meta.AccessRules(t.Context())
		require.NoError(t, err)
		for _, r := range old {
			require.NoError(t, e.meta.DeleteAccessRule(t.Context(), r.ID))
		}
		w := e.as(auth.Admin, "POST", "/access-rules", map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{}, "role": "limited", "global": true,
			"private": false, "vrfs": []int{}, "search": true, "history": false, "ranges": ranges})
		require.Equal(t, 200, w.Code, w.Body.String())
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/stream", nil)
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(r)
		require.NoError(t, err)
		t.Cleanup(func() { _ = res.Body.Close() })
		require.Equal(t, 200, res.StatusCode)
		in := bufio.NewScanner(res.Body)
		return func() (u live.Update) {
			for in.Scan() {
				if d, ok := strings.CutPrefix(in.Text(), "data: "); ok && d != "{}" {
					require.NoError(t, json.Unmarshal([]byte(d), &u))
					return u
				}
			}
			t.Fatal("the stream ended")
			return u
		}
	}
	go func() {
		for t.Context().Err() == nil {
			_ = e.meta.Notify(t.Context(), `{"topic":"routes","n":7,"o":2,"k":["20.0.0.0/8"]}`)
			time.Sleep(200 * time.Millisecond)
		}
	}()
	next := follow([]string{})
	u := next()
	for u.Routes == 0 { // The feed says first that it has connected.
		u = next()
	}
	assert.Zero(t, u.Routes%2, "not the 7 of the whole network")
	u = next()
	assert.Positive(t, u.Routes)
	assert.Empty(t, u.Topics, "it said a moment ago that something changed")
	next = follow([]string{"20.0.0.0/8"})
	for u = next(); len(u.Topics) == 0 || u.Topics[0] != live.Routes; u = next() {
		assert.Zero(t, u.Routes)
	}
	assert.Zero(t, u.Routes, "who sees some addresses learns nothing about the others")
}
