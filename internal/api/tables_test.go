package api_test

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
