package api_test

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

type tables struct {
	NLRI   string   `json:"nlri"`
	Kind   string   `json:"kind"`
	VRFs   []string `json:"vrfs"`
	Count  *int     `json:"vrf_count"`
	PeerRD string   `json:"peer_rd"`
}

func TestRoutingTables(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	many := make([]string, 12)
	for i := range many {
		many[i] = fmt.Sprintf("65000:1%02d", i)
	}
	const rd = "65000:1"
	e.feed.Announce(at, "vpnv4", rd, "10.1.0.0/16", testdb.Targets(many...))
	e.feed.Announce(at, "vpnv4", rd, "10.2.0.0/16", testdb.Targets("65000:999"))
	// A target on a route of the global table puts it into no VRF.
	e.feed.Announce(at, "ipv4-unicast", "", "20.1.0.0/16", testdb.Targets(many...))
	peer := e.feed.Peer
	e.feed.Peer = &pb.Peer{Id: "p9", Source: "bmp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.9", Asn: 65000, SessionId: 1, Rib: "loc-rib", Distinguisher: "65000:5"}
	e.feed.Announce(at, "ipv4-unicast", "", "30.1.0.0/16", testdb.Targets(many...))
	e.feed.Peer = peer
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: at, SessionID: 1}))
	require.NoError(t, e.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "LAST", Customer: "Acme", Import: []string{many[11]}, Export: []string{}}}))

	from := url.QueryEscape(at.Add(-time.Hour).UTC().Format(time.RFC3339))
	for _, path := range []string{"/routes", "/routes/destinations", "/events?from=" + from} {
		got := map[string]tables{}
		for _, r := range get[page[tables]](e, path).Items {
			got[r.NLRI] = r
		}
		require.Len(t, got, 4, path)
		for nlri, want := range map[string][]string{"10.1.0.0/16": {"LAST"}, "10.2.0.0/16": {}, "20.1.0.0/16": {}, "30.1.0.0/16": {"LAST"}} {
			assert.Equal(t, want, got[nlri].VRFs, "%s %s", path, nlri)
			require.NotNil(t, got[nlri].Count, path)
			assert.Len(t, want, *got[nlri].Count, "%s %s", path, nlri)
		}
	}

	type member struct {
		ID                     int64
		Name, Customer, Target string
	}
	type fleet struct {
		Routers []struct{ Router string }
		VRFs    []member `json:"vrfs"`
		Count   int      `json:"vrf_count"`
	}
	f := get[fleet](e, "/routes/routers?family=vpnv4&nlri=10.1.0.0/16&rd="+rd)
	require.Len(t, f.Routers, 1)
	require.Len(t, f.VRFs, 1)
	assert.Equal(t, 1, f.Count)
	f.VRFs[0].ID = 0
	assert.Equal(t, member{Name: "LAST", Customer: "Acme", Target: many[11]}, f.VRFs[0])
	f = get[fleet](e, "/routes/routers?address=20.1.2.3")
	assert.NotNil(t, f.VRFs)
	assert.Empty(t, f.VRFs)

	// A withdrawal has no targets, so nobody can tell the VRF from it.
	e.feed.Withdraw(time.Now().Add(-time.Minute), "vpnv4", rd, "10.1.0.0/16")
	for _, r := range get[page[tables]](e, "/events?nlri=10.1.0.0/16&from="+from).Items {
		if r.Kind == "withdraw" {
			assert.Nil(t, r.Count, "unknown is not none")
			return
		}
	}
	t.Fatal("no withdrawal")
}

// Routers report VRFs over BMP without a distinguisher in the route, so one
// prefix in many of them is one destination.
func TestManyMonitoredVRFs(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	const n = 230
	vrfs := make([]metastore.VRF, n)
	for i := range n {
		rt := fmt.Sprintf("65000:%d", 1000+i)
		vrfs[i] = metastore.VRF{Name: fmt.Sprintf("V%03d", i), Import: []string{rt}, Export: []string{}}
		e.feed.Peer = &pb.Peer{Id: fmt.Sprintf("p%d", i), Source: "bmp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.9", Asn: 65000, SessionId: 1, Rib: "loc-rib", Distinguisher: rt}
		e.feed.Announce(at, "ipv4-unicast", "", "0.0.0.0/0", testdb.Targets(rt))
	}
	require.NoError(t, e.meta.ImportVRFs(t.Context(), vrfs))
	require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p0", Source: "bmp", Router: "10.0.0.1", RouterName: "rr1", Families: []string{}, Since: at, SessionID: 1}))
	d := get[page[tables]](e, "/routes/destinations").Items
	require.Len(t, d, 1)
	assert.Equal(t, []string{"V000", "V001", "V002"}, d[0].VRFs)
	assert.Equal(t, n, *d[0].Count)
	f := get[struct {
		Count int `json:"vrf_count"`
	}](e, "/routes/routers?family=ipv4-unicast&nlri=0.0.0.0/0")
	assert.Equal(t, n, f.Count, "the route page says the same")
}

// A router without MPLS has VRFs that nothing but BMP tells of: no route
// targets, and for a distinguisher a number that it made up.
func TestVRFsWithoutTargets(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	in := func(router, rd, name string) {
		id := router + rd
		e.feed.Peer = &pb.Peer{Id: id, Source: "bmp", Router: "10.0.0." + router[1:], RouterName: router, Address: "10.0.0." + router[1:], Asn: 65000, SessionId: 1, Rib: "loc-rib", Distinguisher: rd}
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: id, Source: "bmp", Router: "10.0.0." + router[1:], RouterName: router, Address: "10.0.0." + router[1:],
			VRFRD: rd, VRFName: name, RIB: "loc-rib", Families: []string{}, Since: at, SessionID: 1}))
	}
	in("r1", "0:5", "AS1050")
	e.feed.Announce(at, "ipv4-unicast", "", "1.1.1.0/24")
	e.feed.Announce(at, "ipv4-unicast", "", "8.8.0.0/16")
	e.feed.Announce(at, "ipv4-unicast", "", "9.9.9.0/24")
	in("r2", "0:7", "AS1050") // The same VRF has another number there.
	e.feed.Announce(at, "ipv4-unicast", "", "1.1.1.0/24")
	in("r3", "0:5", "") // The same number, another VRF.
	e.feed.Announce(at, "ipv4-unicast", "", "9.9.9.0/24")
	in("r4", "", "")
	e.feed.Announce(at, "ipv4-unicast", "", "8.0.0.0/8")

	type table struct {
		Name, Prefix string
		Routers      int
	}
	type fleet struct {
		Table   string
		Tables  []table
		Routers []struct{ Router, Basis, Prefix string }
	}
	look := func(q string) fleet { return get[fleet](e, "/routes/routers?"+q) }

	f := look("address=1.1.1.1")
	assert.Equal(t, "AS1050", f.Table, "the only table that has it")
	require.Len(t, f.Routers, 2, "of the others nobody expects it")
	assert.Equal(t, "loc-rib", f.Routers[0].Basis)
	assert.Equal(t, "1.1.1.0/24", f.Routers[1].Prefix)
	assert.Equal(t, []table{{"AS1050", "1.1.1.0/24", 2}}, f.Tables)
	assert.Equal(t, 200, e.as(auth.Viewer, "GET", "/routes/router?address=1.1.1.1&router=r2", nil).Code, "it asks the same table")

	f = look("address=8.8.8.8")
	assert.Empty(t, f.Table, "the global table goes first")
	assert.Equal(t, []table{{"AS1050", "8.8.0.0/16", 1}}, f.Tables)
	for _, r := range f.Routers {
		if r.Router == "r4" {
			assert.Equal(t, "8.0.0.0/8", r.Prefix, "a longer match of another table does not count")
		} else {
			assert.Equal(t, "none", r.Basis, r.Router)
		}
	}
	f = look("address=8.8.8.8&vrf=as1050")
	assert.Equal(t, "AS1050", f.Table)
	require.Len(t, f.Routers, 2)
	assert.Equal(t, "8.8.0.0/16", f.Routers[0].Prefix)
	assert.Equal(t, "none", f.Routers[1].Basis, "it has the VRF, but not the route")

	f = look("address=9.9.9.9")
	assert.Empty(t, f.Table, "nobody can tell which of two is meant")
	assert.Equal(t, []table{{"0:5 on r3", "9.9.9.0/24", 1}, {"AS1050", "9.9.9.0/24", 1}}, f.Tables)
	f = look("address=9.9.9.9&vrf=" + url.QueryEscape("0:5 on r3"))
	require.Len(t, f.Routers, 1)
	assert.Equal(t, "r3", f.Routers[0].Router)

	type found struct {
		NLRI    string   `json:"nlri"`
		Router  string   `json:"router_name"`
		Tables  []string `json:"tables"`
		Routers int      `json:"routers"`
	}
	list := func(path, q string) []found {
		return get[page[found]](e, path+"?q="+url.QueryEscape(q)).Items
	}
	assert.Len(t, list("/routes", "vrf:AS1050"), 4)
	assert.Len(t, list("/routes", "rd:0:5"), 4)
	assert.Len(t, list("/routes", "table:vpn"), 5)
	assert.Len(t, list("/routes", "table:global"), 1)
	assert.Len(t, list("/routes", "8.8.8.8"), 2, "each table has its own longest match")
	assert.Equal(t, []string{"AS1050"}, list("/routes", "vrf:AS1050")[0].Tables)
	assert.Equal(t, []found{{NLRI: "9.9.9.0/24", Tables: []string{"0:5 on r3", "AS1050"}, Routers: 2}}, list("/routes/destinations", "9.9.9.9"))

	type dest struct{ Table string }
	ds := get[page[dest]](e, "/routes/lookup?address=9.9.9.9").Items
	assert.ElementsMatch(t, []dest{{"AS1050"}, {"0:5 on r3"}}, ds, "one answer for each table")
	assert.Len(t, get[page[dest]](e, "/routes/lookup?address=9.9.9.9&vrf=AS1050").Items, 1)
	terms := get[page[api.Suggestion]](e, "/search/suggestions?q=vrf:as").Items
	require.Len(t, terms, 1)
	assert.Equal(t, api.Suggestion{Term: "vrf:AS1050", Kind: "vrf", Name: "AS1050", Hint: "Reported by 2 routers"}, terms[0])

	// A VRF of the catalog with this name has both: what its targets import, and
	// what routers report under its name.
	in("r4", "", "")
	e.feed.Announce(at, "vpnv4", "65000:1", "1.1.0.0/16", testdb.Targets("65000:1"))
	e.feed.Announce(at, "ipv4-unicast", "", "1.0.0.0/8", testdb.Targets("65000:1")) // No VPN route.
	require.NoError(t, e.meta.ImportVRFs(t.Context(), []metastore.VRF{{Name: "AS1050", Import: []string{"65000:1"}, Export: []string{}}}))
	assert.Len(t, list("/routes", "vrf:AS1050"), 5)
	assert.Len(t, get[page[api.Suggestion]](e, "/search/suggestions?q=vrf:as").Items, 1)
}
