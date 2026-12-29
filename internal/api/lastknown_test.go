package api_test

import (
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
)

// While a session is down and its routes are kept, every answer with one of them
// says so.
func TestLastKnownRoutes(t *testing.T) {
	e := setup(t)
	e.serve(func(c *api.Config) { c.HoldRoutes = 5 * time.Minute })
	ctx := t.Context()
	require.NoError(t, e.meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	now := time.Now().Truncate(time.Microsecond)
	up, down := now.Add(-time.Hour), now.Add(-2*time.Minute)
	const v4 = "ipv4-unicast"
	router := func(id, name string, since time.Time) *metastore.Peer {
		return &metastore.Peer{Collector: "col-1", ID: id, Source: "bgp", Router: name, RouterName: name, Families: []string{v4}, RIB: "adj-in-pre", Since: since, SessionID: since.UnixNano(), TableID: up.UnixNano()}
	}
	for id, name := range map[string]string{"p1": "rr1", "p2": "rr2"} {
		require.NoError(t, e.meta.PeerUp(ctx, router(id, name, up)))
		e.feed.Peer = &pb.Peer{Id: id, Source: "bgp", Router: name, RouterName: name, SessionId: uint64(up.UnixNano()), Rib: "adj-in-pre"}
		e.feed.Announce(up.Add(time.Second), v4, "", "20.0.0.0/8")
		if id == "p1" {
			e.feed.Announce(up.Add(time.Second), v4, "", "20.1.0.0/16")
		}
	}

	type R struct {
		NLRI   string     `json:"nlri"`
		Router string     `json:"router_name"`
		Since  *time.Time `json:"last_known_since"`
	}
	type D struct {
		Paths []struct{ Route R } `json:"paths"`
	}
	type V struct {
		Selected   []R                 `json:"selected"`
		Candidates []struct{ Route R } `json:"candidates"`
	}
	// marked collects where the mark is, and checks its time.
	marked := func(at string) []string {
		t.Helper()
		out := []string{}
		note := func(where string, rs ...R) {
			for _, r := range rs {
				if r.Since != nil {
					assert.WithinDuration(t, down, *r.Since, time.Millisecond, where)
					out = append(out, where+" "+r.NLRI+" "+r.Router)
				}
			}
		}
		note("routes", get[page[R]](e, "/routes?limit=10"+at).Items...)
		note("destinations", get[page[R]](e, "/routes/destinations?limit=10"+at).Items...)
		for _, d := range append(get[page[D]](e, "/routes/lookup?address=20.0.0.1"+at).Items, get[D](e, "/routes/detail?family=ipv4-unicast&nlri=20.0.0.0/8"+at)) {
			for _, p := range d.Paths {
				note("path", p.Route)
			}
		}
		for _, name := range []string{"rr1", "rr2"} {
			v := get[V](e, "/routes/router?address=20.0.0.1&router="+name+at)
			note("view", v.Selected...)
			for _, c := range v.Candidates {
				note("candidate", c.Route)
			}
		}
		return out
	}
	assert.Empty(t, marked(""))

	require.NoError(t, e.meta.PeerKept(ctx, router("p1", "rr1", up), down, "gone"))
	during := []string{
		"routes 20.0.0.0/8 rr1", "routes 20.1.0.0/16 rr1", "destinations 20.1.0.0/16 ",
		"path 20.0.0.0/8 rr1", "path 20.0.0.0/8 rr1", "view 20.0.0.0/8 rr1", "candidate 20.0.0.0/8 rr1",
	}
	assert.ElementsMatch(t, during, marked(""), "20.0.0.0/8 has another router")
	for _, p := range get[struct {
		Paths []struct{ Route R }
	}](e, "/routes/routers?address=20.0.0.1").Paths {
		assert.Nil(t, p.Route.Since, "it stands for all routers that use it")
	}
	peers := get[page[api.PeerInfo]](e, "/peers?router=rr1").Items
	require.Len(t, peers, 1)
	assert.WithinDuration(t, down, *peers[0].HeldSince, time.Millisecond)
	assert.WithinDuration(t, down.Add(5*time.Minute), *peers[0].HeldUntil, time.Millisecond)

	// People without an account learn it of the routes that they see.
	require.Equal(t, 200, e.as(auth.Admin, "POST", "/access-rules", map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{}, "role": "limited", "global": true, "private": false,
		"vrfs": []int{}, "search": true, "history": true, "ranges": []string{}}).Code)
	w := e.do(&req{method: "GET", path: "/api/v1/routes/router?address=20.1.0.1&router=rr1"})
	require.Equal(t, 200, w.Code, w.Body.String())
	var v V
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
	require.NotEmpty(t, v.Selected)
	assert.NotNil(t, v.Selected[0].Since)

	require.NoError(t, e.meta.PeerUp(ctx, router("p1", "rr1", down.Add(time.Minute))))
	assert.Empty(t, marked(""), "it is back")
	at := func(x time.Time) string { return "&at=" + url.QueryEscape(x.UTC().Format(time.RFC3339Nano)) }
	assert.Empty(t, marked(at(down.Add(-time.Second))))
	assert.ElementsMatch(t, during, marked(at(down.Add(30*time.Second))))
	assert.Empty(t, marked(at(down.Add(90*time.Second))))
	peers = get[page[api.PeerInfo]](e, "/peers?router=rr1").Items
	assert.Nil(t, peers[0].HeldSince)
	assert.Nil(t, peers[0].HeldUntil)
	assert.True(t, get[perspective.View](e, "/routes/router?address=20.0.0.1&router=rr1").Up)
}
