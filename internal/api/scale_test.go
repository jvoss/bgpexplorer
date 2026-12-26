package api_test

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

type routerRow struct {
	Name, Location, Address string
	Collectors              []string
	Sessions, Down, Lost    int
	Resets                  int
	Routes                  uint64
}

type routerPage struct {
	Items                        []routerRow
	Total, Routers, Up, Sessions int
}

func (e *env) peer(id, router, location string, more func(*metastore.Peer)) {
	e.t.Helper()
	p := &metastore.Peer{Collector: "col-1", ID: id, Source: "bgp", RIB: "adj-in-pre", Router: router, RouterName: id, Address: router, Location: location, Families: []string{}, Since: time.Now().Add(-time.Hour), SessionID: 1}
	if more != nil {
		more(p)
	}
	require.NoError(e.t, e.meta.PeerUp(e.t.Context(), p))
}

func names(rs []routerRow) []string {
	out := make([]string, len(rs))
	for i := range rs {
		out[i] = rs[i].Name
	}
	return out
}

func TestRoutersArePaged(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	for i := range 12 {
		e.peer(fmt.Sprintf("r%d", i), fmt.Sprintf("10.0.0.%d", i+1), []string{"Berlin", "Oslo"}[i%2], nil)
	}
	e.peer("n1", "10.0.0.3", "Berlin", func(p *metastore.Peer) {
		p.RouterName, p.Source, p.Address, p.ASN = "r2", "bmp", "192.0.2.7", 174
	})
	require.NoError(t, e.meta.PeerDown(t.Context(), &metastore.Peer{Collector: "col-1", ID: "n1", SessionID: 1}, time.Now(), "gone"))
	require.NoError(t, e.meta.PeerDown(t.Context(), &metastore.Peer{Collector: "col-1", ID: "r5", SessionID: 1}, time.Now(), "gone"))

	p := get[routerPage](e, "/routers?limit=5")
	assert.Equal(t, []string{"r2", "r5", "r0", "r1", "r3"}, names(p.Items), "trouble comes first, and 10 after 9")
	assert.Equal(t, []int{12, 12, 11, 13}, []int{p.Total, p.Routers, p.Up, p.Sessions})
	assert.Equal(t, routerRow{Name: "r2", Location: "Berlin", Address: "10.0.0.3", Collectors: []string{"col-1"}, Sessions: 2, Down: 1, Lost: 1, Resets: 1}, p.Items[0])
	assert.Equal(t, []string{"r10", "r11"}, names(get[routerPage](e, "/routers?limit=5&offset=10").Items))
	p = get[routerPage](e, "/routers?q=oslo&sort=name&desc=true&limit=2")
	assert.Equal(t, []string{"r11", "r9"}, names(p.Items))
	assert.Equal(t, 6, p.Total)
	assert.Equal(t, 12, p.Routers)
	assert.Equal(t, []string{"r2", "r5"}, names(get[routerPage](e, "/routers?problems=true").Items))
	assert.Empty(t, get[routerPage](e, "/routers?offset=5000").Items)

	assert.Len(t, get[page[metastore.Peer]](e, "/peers?router=r2").Items, 2)
	assert.Len(t, get[page[metastore.Peer]](e, "/peers").Items, 13)

	type owner struct {
		Address, Router string
		AS              int64 `json:"neighbor_as"`
	}
	assert.Equal(t, []owner{{"10.0.0.3", "r2", 0}, {"192.0.2.7", "r2", 174}}, get[page[owner]](e, "/routers/owners?address=10.0.0.3,192.0.2.7,192.0.2.99").Items)

	log := get[page[metastore.PeerEvent]](e, "/peers/events?limit=3").Items
	require.Len(t, log, 3)
	next := get[page[metastore.PeerEvent]](e, fmt.Sprintf("/peers/events?limit=100&before=%d", log[2].ID)).Items
	assert.Len(t, next, 12)
	assert.NotContains(t, next, log[2])
	assert.Len(t, get[page[metastore.PeerEvent]](e, "/peers/events?q=GONE").Items, 2)
	assert.Empty(t, get[page[metastore.PeerEvent]](e, "/peers/events?q=100%25").Items, "a percent sign is only a percent sign")

	type collector struct {
		ID                string
		Sessions, Standby int
	}
	assert.Equal(t, []collector{{"col-1", 11, 0}}, get[page[collector]](e, "/collectors").Items)
}

func TestAnomaliesAreSearched(t *testing.T) {
	e := setup(t)
	for i := range 3 {
		_, err := e.meta.RecordAnomalies(t.Context(), []metastore.Anomaly{{Fingerprint: strconv.Itoa(i), Kind: "moas", Severity: "warning", Title: fmt.Sprintf("Prefix %d is new", i), NLRI: fmt.Sprintf("10.%d.0.0/16", i), Details: []byte("{}"), FirstSeen: time.Now(), LastSeen: time.Now()}})
		require.NoError(t, err)
	}
	assert.Len(t, get[page[metastore.Anomaly]](e, "/anomalies?q=prefix").Items, 3)
	assert.Len(t, get[page[metastore.Anomaly]](e, "/anomalies?q=10.2.").Items, 1)
}

type version struct {
	ID, Kind string
	Lasted   *float64 `json:"lasted_seconds"`
	Routers  int
	Names    []string `json:"router_names"`
	Changes  int
	Route    struct {
		ASPath string `json:"as_path"`
		Router string `json:"router_name"`
	}
	Before *struct {
		ASPath string `json:"as_path"`
	}
}

func TestVersions(t *testing.T) {
	e := setup(t)
	at := time.Now().Add(-time.Hour)
	on := func(i int) {
		id := fmt.Sprintf("r%d", i)
		e.feed.Peer = &pb.Peer{Id: id, Source: "bgp", Router: "10.0.0." + id[1:], RouterName: id, Address: "10.0.0." + id[1:], Asn: 65000, SessionId: 1, Rib: "adj-in-pre"}
	}
	const p = "20.1.0.0/16"
	for i := range 60 {
		on(i)
		e.feed.Announce(at.Add(time.Duration(i)*10*time.Millisecond), "ipv4-unicast", "", p, testdb.Path("174 1", 174, 1))
		e.feed.Announce(at.Add(time.Minute+time.Duration(i)*300*time.Millisecond), "ipv4-unicast", "", p, testdb.Path("6939 1", 6939, 1))
	}
	on(1)
	e.feed.Announce(at.Add(2*time.Minute), "ipv4-unicast", "", p, testdb.Path("6939 1", 6939, 1))
	e.feed.Withdraw(at.Add(3*time.Minute), "ipv4-unicast", "", p)
	e.feed.Announce(at.Add(4*time.Minute), "ipv4-unicast", "", p, testdb.Path("6939 1", 6939, 1))
	e.feed.Announce(at.Add(4*time.Minute), "ipv4-unicast", "", "20.2.0.0/16")

	const path = "/routes/versions?family=ipv4-unicast&nlri=20.1.0.0/16"
	vs := get[page[version]](e, path).Items
	kinds := func(vs []version) (out []string) {
		for _, v := range vs {
			out = append(out, fmt.Sprintf("%s %d", v.Kind, v.Routers))
		}
		return out
	}
	require.Equal(t, []string{"back 1", "withdrawn 1", "changed 60", "first 60"}, kinds(vs), "a change that takes 18 seconds to reach everybody is one")
	assert.Equal(t, "174 1", vs[2].Before.ASPath)
	assert.Equal(t, "6939 1", vs[2].Route.ASPath)
	assert.Len(t, vs[2].Names, 50)
	assert.Equal(t, 60, vs[2].Changes)
	assert.InDelta(t, 60, *vs[1].Lasted, 0.1)
	assert.Equal(t, "6939 1", vs[1].Before.ASPath, "what was withdrawn")
	assert.Equal(t, "6939 1", vs[0].Before.ASPath, "what there was before it went away")
	assert.Nil(t, vs[3].Before)
	assert.Nil(t, vs[3].Lasted)

	assert.Equal(t, []string{"again 1"}, kinds(get[page[version]](e, path+"&again=true").Items))
	assert.Equal(t, []string{"back 1", "withdrawn 1", "changed 1", "first 1"}, kinds(get[page[version]](e, path+"&router=r1").Items))
	assert.Equal(t, []string{"changed 1", "first 1"}, kinds(get[page[version]](e, path+"&router=r2").Items))
	first := get[page[version]](e, path+"&limit=2").Items
	assert.Equal(t, []string{"changed 60", "first 60"}, kinds(get[page[version]](e, path+"&before="+first[1].ID).Items))
	// The version before counts even if it is older than the time asked for.
	from := at.Add(30 * time.Second).UTC().Format("2006-01-02T15:04:05Z")
	assert.Equal(t, []string{"back 1", "withdrawn 1", "changed 60"}, kinds(get[page[version]](e, path+"&from="+from).Items))
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes/versions?family=ipv4-unicast", nil).Code)
}

func TestEgressShares(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	at := time.Now().Add(-time.Hour)
	for i := range 6 {
		id := fmt.Sprintf("r%d", i)
		addr := fmt.Sprintf("10.0.0.%d", i+1)
		e.peer(id, addr, []string{"Berlin", "Oslo", ""}[i%3], nil)
		e.feed.Peer = &pb.Peer{Id: id, Source: "bgp", Router: addr, RouterName: id, Address: addr, Asn: 65000, SessionId: 1, Rib: "adj-in-pre"}
		for n := range 4 {
			e.feed.Announce(at, "ipv4-unicast", "", fmt.Sprintf("20.%d.0.0/16", n), testdb.NextHop(fmt.Sprintf("10.0.0.%d", 1+n%3)))
		}
	}
	type share struct {
		Name         string
		Routers      int
		Destinations uint64
		Uses         []uint64
		Others       uint64
	}
	type shares struct {
		Exits  []string
		Others int
		Items  []share
		Total  int
	}
	s := get[shares](e, "/analytics/egress/shares?family=ipv4-unicast&by=location&exits=2")
	assert.Equal(t, shares{Exits: []string{"r0", "r1"}, Others: 1, Total: 3, Items: []share{
		{"Berlin", 2, 8, []uint64{4, 2}, 2}, {"Oslo", 2, 8, []uint64{4, 2}, 2}, {"", 2, 8, []uint64{4, 2}, 2},
	}}, s)
	s = get[shares](e, "/analytics/egress/shares?family=ipv4-unicast&by=router&limit=2&offset=2&sort=name&desc=true")
	assert.Equal(t, []string{"r3", "r2"}, []string{s.Items[0].Name, s.Items[1].Name})
	assert.Equal(t, 6, s.Total)
	assert.Equal(t, 1, get[shares](e, "/analytics/egress/shares?family=ipv4-unicast&by=router&q=R4").Total)
}
