package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// exchanges plays the part of PeeringDB. AS7018 meets 2914 and 6939 at one
// exchange. 3356 is elsewhere.
func exchanges(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := `{"data":[]}`
		switch q := r.URL.Query(); {
		case r.URL.Path == "/api/net":
			a = `{"data":[{"asn":2914,"policy_general":"Open"}]}`
		case q.Get("asn") == "7018":
			a = `{"data":[{"asn":7018,"ix_id":1,"ixlan_id":11,"name":"DE-CIX Frankfurt"},{"asn":7018,"ix_id":2,"ixlan_id":12,"name":"AMS-IX"}]}`
		case q.Get("asn") == "701":
			w.WriteHeader(http.StatusBadGateway)
		case q.Get("ixlan_id__in") == "11,12":
			a = `{"data":[{"asn":7018,"ix_id":1},{"asn":2914,"ix_id":1},{"asn":2914,"ix_id":2},{"asn":6939,"ix_id":1}]}`
		}
		_, _ = w.Write([]byte(a))
	}))
	t.Cleanup(s.Close)
	return s.URL
}

const v4 = "ipv4-unicast"

func TestOwnPrefixes(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", LocalASN: 65000, Families: []string{}, Since: time.Now(), SessionID: 1}))
	at := time.Now().Add(-time.Hour)
	inside := testdb.Path("")
	e.feed.Announce(at, v4, "", "20.1.0.0/16", inside)
	e.feed.Announce(at, v4, "", "20.2.0.0/16", inside)
	e.feed.Announce(at, v4, "", "20.3.0.0/16", inside)
	e.feed.Announce(at, v4, "", "20.3.1.1/32", inside)                         // Internal detail.
	e.feed.Announce(at, v4, "", "10.0.0.0/8", inside)                          // Private.
	e.feed.Announce(at, v4, "", "20.9.0.0/16", testdb.Path("3356 9", 3356, 9)) // Of others.
	require.NoError(t, e.rpki.Load(strings.NewReader(`{"roas":[{"asn":65000,"prefix":"20.1.0.0/16","maxLength":24},{"asn":1,"prefix":"20.2.0.0/16","maxLength":16}]}`)))

	// Some keep the internet in a VRF. What customers have in theirs is not ours.
	vrf := &testdb.Feed{T: t, Store: e.routes, Peer: &pb.Peer{Id: "v1", Source: "bmp", Router: "10.0.0.2", RouterName: "edge1", Address: "10.0.0.2", Asn: 65000, SessionId: 1, Rib: "loc-rib", Distinguisher: "0:5"}}
	vrf.Announce(at, v4, "", "20.3.0.0/16", testdb.Path("65000", 65000))
	vrf.Announce(at, v4, "", "20.8.0.0/16", inside)

	type answer struct {
		Items                        []api.OwnPrefix
		Total, Valid, Invalid, Loose int
		NotFound                     int `json:"not_found"`
		Networks                     []metastore.ASRange
	}
	a := get[answer](e, "/insights/own-prefixes")
	require.Len(t, a.Items, 3)
	assert.Equal(t, []int{3, 1, 1, 1, 1}, []int{a.Total, a.Valid, a.Invalid, a.NotFound, a.Loose})
	assert.EqualValues(t, 2, a.Items[2].Routers, "also in the VRF")
	assert.Equal(t, "20.1.0.0/16 up to /24", a.Items[0].Loose)
	assert.Equal(t, []uint32{65000}, a.Items[0].Origins)
	assert.EqualValues(t, 65000, a.Networks[0].First, "what routers use, as long as nobody says more")
	for q, want := range map[string]int{"?show=invalid": 1, "?show=loose": 1, "?q=20.2.0.0/15": 2, "?q=20.3.9.9": 1, "?q=AS65000&limit=2&skip=2": 1, "?q=AS9": 0} {
		assert.Len(t, get[answer](e, "/insights/own-prefixes"+q).Items, want, q)
	}
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/insights/own-prefixes?q=nonsense", nil).Code)

	require.Equal(t, 204, e.as(auth.Operator, "POST", "/as-names/own", map[string]any{"first": 9, "name": "Our other network", "ours": true}).Code)
	own, err := e.meta.OwnNetworks(t.Context())
	require.NoError(t, err)
	require.Len(t, own, 1, "marked networks replace the guess")
	assert.EqualValues(t, 9, own[0].First)
}

func TestNeighborsAndWhatIf(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	routes := func(name string, i int, hop string, paths map[string][]uint32) {
		addr := fmt.Sprintf("10.0.0.%d", i)
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: name, Source: "bgp", RouterName: name, Router: addr, BGPID: fmt.Sprintf("10.255.0.%d", i), LocalASN: 7018, Families: []string{}, Since: at, SessionID: 1}))
		f := &testdb.Feed{T: t, Store: e.routes, Peer: &pb.Peer{Id: name, Source: "bgp", Router: addr, RouterName: name, Address: addr, Asn: 7018, SessionId: 1, Rib: "adj-in-pre"}}
		for p, as := range paths {
			f.Announce(at, v4, "", p, testdb.Path(strings.Trim(fmt.Sprint(as), "[]"), as...), testdb.NextHop(hop))
		}
	}
	routes("fra1", 1, "10.255.0.1", map[string][]uint32{"20.1.0.0/16": {3356, 2914}, "20.2.0.0/16": {3356, 2914, 15169}, "20.3.0.0/16": {3356}})
	routes("ams1", 2, "10.255.0.2", map[string][]uint32{"20.1.0.0/16": {174, 2914}, "20.4.0.0/16": {174, 6939}})

	ns := get[page[routestore.NeighborUse]](e, "/insights/neighbors").Items
	require.Len(t, ns, 2)
	assert.Equal(t, routestore.NeighborUse{ASN: 3356, Destinations: 3, Only: 2, Originated: 1, Paths: 3, Routers: 1, PathLength: 2}, ns[0])
	assert.EqualValues(t, 174, ns[1].ASN)

	type outcome struct {
		Outcomes     []routestore.Outcome
		Alternatives []routestore.Alternative
		Hidden       bool
	}
	w := get[outcome](e, "/insights/what-if?router=fra1")
	assert.Empty(t, w.Outcomes, "its own view goes away together with it")
	routes("lon1", 3, "10.255.0.1", map[string][]uint32{"20.2.0.0/16": {3356, 2914, 15169}, "20.1.0.0/16": {3356, 2914}})
	w = get[outcome](e, "/insights/what-if?router=fra1")
	require.Len(t, w.Outcomes, 1)
	o := w.Outcomes[0]
	assert.Equal(t, []uint64{2, 1, 0, 1}, []uint64{o.Affected, o.Stay, o.Move, o.Lost})
	assert.Equal(t, []string{"20.2.0.0/16"}, o.Examples)
	assert.Equal(t, []routestore.Alternative{{Family: v4, To: "ams1", Destinations: 1}}, w.Alternatives, "by the name of the router")
	assert.True(t, w.Hidden)
	// What a router received and turned down is an alternative.
	bmp := &testdb.Feed{T: t, Store: e.routes, Peer: &pb.Peer{Id: "ams1/174", Source: "bmp", Router: "10.0.0.2", RouterName: "ams1", Address: "203.0.113.1", Asn: 174, SessionId: 1, Rib: "adj-in-pre"}}
	bmp.Announce(at, v4, "", "20.2.0.0/16", testdb.Path("174 2914 15169 15169", 174, 2914, 15169, 15169), testdb.NextHop("203.0.113.1"))
	w = get[outcome](e, "/insights/what-if?router=fra1")
	assert.Equal(t, []uint64{2, 1, 1, 0}, []uint64{w.Outcomes[0].Affected, w.Outcomes[0].Stay, w.Outcomes[0].Move, w.Outcomes[0].Lost})
	w = get[outcome](e, "/insights/what-if?asn=3356&family=ipv4-unicast")
	assert.Equal(t, []uint64{3, 1}, []uint64{w.Outcomes[0].Affected, w.Outcomes[0].Lost})
	assert.Equal(t, "174", w.Alternatives[0].To)
	assert.Equal(t, 404, e.as(auth.Viewer, "GET", "/insights/what-if?router=nope", nil).Code)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/insights/what-if", nil).Code)

	type candidates struct {
		ASN       uint32
		State     string
		Exchanges int
		Items     []api.PeeringCandidate
	}
	assert.Equal(t, "off", get[candidates](e, "/insights/peering-candidates").State)
	require.Equal(t, 204, e.as(auth.Admin, "PUT", "/sources", map[string]any{"allow_private": false, "ranges": []string{}, "enabled": []string{"peeringdb"}}).Code)
	c := get[candidates](e, "/insights/peering-candidates")
	assert.EqualValues(t, 7018, c.ASN)
	assert.Equal(t, 2, c.Exchanges)
	require.Len(t, c.Items, 2)
	assert.Equal(t, api.PeeringCandidate{ASN: 2914, Destinations: 2, Originated: 1, Policy: "Open", Exchanges: []string{"AMS-IX", "DE-CIX Frankfurt"}}, c.Items[0])
	for asn, want := range map[string]string{"64500": "private", "1": "unknown", "701": "failed"} {
		assert.Equal(t, want, get[candidates](e, "/insights/peering-candidates?asn="+asn).State)
	}
}

func TestCommunities(t *testing.T) {
	e := setup(t)
	ask := func() []string {
		out := []string{}
		for _, m := range get[page[api.CommunityMeaning]](e, "/communities?community=174:22001,65000:77,1:1").Items {
			out = append(out, m.Text)
		}
		return out
	}
	assert.Equal(t, []string{"", "", ""}, ask())
	require.Equal(t, 204, e.as(auth.Operator, "PUT", "/communities/public", map[string]any{"list": "174:22001,Austria\n65000:nnn,Public"}).Code)
	assert.Equal(t, []string{"Austria", "Public", ""}, ask())
	in := map[string]any{"pattern": "65000:7x", "text": "Customer in region $0"}
	require.Equal(t, 204, e.as(auth.Operator, "POST", "/communities/own", in).Code)
	assert.Equal(t, 409, e.as(auth.Operator, "POST", "/communities/own", in).Code)
	assert.Equal(t, []string{"Austria", "Customer in region 7", ""}, ask(), "your own goes first")
	own := get[struct {
		Items  []metastore.CommunityName
		Public int
	}](e, "/communities/own")
	require.Len(t, own.Items, 1)
	assert.Equal(t, 2, own.Public)
	at := fmt.Sprintf("/communities/own/%d", own.Items[0].ID)
	require.Equal(t, 204, e.as(auth.Operator, "PUT", at, map[string]any{"pattern": "65000:77", "text": "Seven"}).Code)
	require.Equal(t, 204, e.as(auth.Operator, "POST", "/communities/own/import", map[string]any{"communities": []any{map[string]any{"pattern": "65000:77", "text": "New"}, map[string]any{"pattern": "1:1", "text": "One"}}}).Code)
	assert.Equal(t, []string{"Austria", "New", "One"}, ask())
	require.Equal(t, 204, e.as(auth.Operator, "DELETE", at, nil).Code)
	assert.Equal(t, 404, e.as(auth.Operator, "DELETE", at, nil).Code)
	assert.Equal(t, 404, e.as(auth.Operator, "PUT", at, in).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "POST", "/communities/own", map[string]any{"pattern": "x.*", "text": "a"}).Code)
	assert.Equal(t, 422, e.as(auth.Operator, "PUT", "/communities/public", map[string]any{"list": "<html>"}).Code)
}

func TestMaintenance(t *testing.T) {
	e := setup(t)
	now := time.Now()
	in := func(from, to time.Duration) map[string]any {
		return map[string]any{"name": "Fiber work", "starts_at": now.Add(from), "ends_at": now.Add(to), "routers": []string{" fra1 ", "fra1", ""}, "locations": []string{}}
	}
	require.Equal(t, 200, e.as(auth.Operator, "POST", "/maintenance", in(0, time.Hour)).Code)
	ms := get[page[metastore.Maintenance]](e, "/maintenance").Items
	require.Len(t, ms, 1)
	assert.Equal(t, []string{"fra1"}, ms[0].Routers)
	assert.Equal(t, "key", strings.SplitN(ms[0].CreatedBy, ":", 2)[0])
	at := fmt.Sprintf("/maintenance/%d", ms[0].ID)
	require.Equal(t, 200, e.as(auth.Operator, "PUT", at, in(0, 2*time.Hour)).Code)
	for _, bad := range []map[string]any{in(time.Hour, 0), in(-2*time.Hour, -time.Hour), in(0, 40*24*time.Hour)} {
		assert.Equal(t, 422, e.as(auth.Operator, "POST", "/maintenance", bad).Code)
	}
	require.Equal(t, 204, e.as(auth.Operator, "DELETE", at, nil).Code)
	assert.Equal(t, 404, e.as(auth.Operator, "DELETE", at, nil).Code)
}

// Another system plans work by its own ticket numbers.
func TestMaintenanceFromElsewhere(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p", RouterName: "fra1", Router: "10.0.0.1", Location: "Frankfurt", Families: []string{}, Since: time.Now(), SessionID: 1}))
	post := func(name string, routers ...string) api.MaintenanceSaved {
		w := e.as(auth.Operator, "POST", "/maintenance", map[string]any{"name": name, "reference": "CHG-0042", "starts_at": time.Now(), "ends_at": time.Now().Add(time.Hour), "routers": routers})
		require.Equal(t, 200, w.Code, w.Body)
		var m api.MaintenanceSaved
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m))
		return m
	}
	first := post("Line card", "10.0.0.1", "fra1", "fra-1")
	assert.Equal(t, []string{"fra-1"}, first.Unknown, "a typo is reported")
	assert.Equal(t, first.ID, post("Line card, later", "fra1").ID, "the same ticket")
	ms := get[page[metastore.Maintenance]](e, "/maintenance").Items
	require.Len(t, ms, 1)
	assert.Equal(t, "Line card, later", ms[0].Name)
	assert.Equal(t, 403, e.as(auth.Viewer, "DELETE", "/maintenance/by-reference/CHG-0042", nil).Code)
	require.Equal(t, 204, e.as(auth.Operator, "DELETE", "/maintenance/by-reference/CHG-0042", nil).Code)
	assert.Equal(t, 404, e.as(auth.Operator, "DELETE", "/maintenance/by-reference/CHG-0042", nil).Code)
}
