package api_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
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
	assert.InDelta(t, 119.7, *vs[1].Lasted, 0.1, "sent again meanwhile, but no different")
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

func (v version) String() string {
	was := ""
	if v.Before != nil {
		was = v.Before.ASPath
	}
	now := v.Route.ASPath
	if v.Kind == "withdrawn" {
		now = "" // Its attributes are those it had.
	}
	return fmt.Sprintf("%s %s < %s", v.Kind, now, was)
}

func stories(vs []version) []string {
	out := make([]string, len(vs))
	for i := range vs {
		out[i] = vs[i].String()
	}
	return out
}

// Most routes stay the same for weeks.
func TestAChangeAfterALongTime(t *testing.T) {
	const path = "/routes/versions?family=ipv4-unicast&nlri=20.1.0.0/16"
	const day = 24 * time.Hour
	for name, snapshot := range map[string]time.Duration{"without a snapshot": 0, "with one": 2 * day} {
		t.Run(name, func(t *testing.T) {
			e, now := setup(t), time.Now()
			e.feed.Announce(now.Add(-20*day), "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("1 2", 1, 2))
			e.feed.Announce(now.Add(-19*day), "ipv4-unicast", "", "20.9.0.0/16", testdb.Path("1 2", 1, 2))
			if snapshot > 0 {
				require.NoError(t, e.routes.Keyframe(t.Context(), now.Add(-snapshot), nil))
			}
			e.feed.Announce(now.Add(-time.Hour), "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("1 3", 1, 3))
			e.feed.Withdraw(now.Add(-time.Minute), "ipv4-unicast", "", "20.1.0.0/16")
			e.feed.Withdraw(now.Add(-time.Minute), "ipv4-unicast", "", "20.9.0.0/16")
			vs := get[page[version]](e, path).Items
			require.Equal(t, []string{"withdrawn  < 1 3", "changed 1 3 < 1 2"}, stories(vs))
			assert.InDelta(t, (20*day - time.Hour).Seconds(), *vs[1].Lasted, 5)
			assert.Equal(t, []string{"withdrawn  < 1 2"}, stories(get[page[version]](e, "/routes/versions?family=ipv4-unicast&nlri=20.9.0.0/16").Items))
			soon := now.Add(-30 * time.Minute).UTC().Format(time.RFC3339)
			assert.Equal(t, []string{"withdrawn  < 1 3"}, stories(get[page[version]](e, path+"&from="+soon).Items))
		})
	}
}

func TestARepeatedRouteKeepsItsAge(t *testing.T) {
	e, at := setup(t), time.Now().Add(-10*time.Hour)
	const p = "20.1.0.0/16"
	e.feed.Announce(at, "ipv4-unicast", "", p, testdb.Path("1 2", 1, 2))
	e.feed.Announce(at.Add(8*time.Hour), "ipv4-unicast", "", p, testdb.Path("1 2", 1, 2))
	e.feed.Announce(at.Add(9*time.Hour), "ipv4-unicast", "", p, testdb.Path("1 3", 1, 3))
	vs := get[page[version]](e, "/routes/versions?family=ipv4-unicast&nlri="+p).Items
	require.Equal(t, []string{"changed 1 3 < 1 2", "first 1 2 < "}, stories(vs))
	assert.InDelta(t, (9 * time.Hour).Seconds(), *vs[0].Lasted, 1)
}

func TestVersionsKeepRoutesApart(t *testing.T) {
	e, at := setup(t), time.Now().Add(-time.Hour)
	e.feed.Announce(at, "vpnv4", "1:1", "10.2.0.0/16", testdb.Path("1 2", 1, 2))
	e.feed.Announce(at.Add(time.Minute), "vpnv4", "2:2", "10.2.0.0/16", testdb.Path("1 3", 1, 3))
	assert.Equal(t, []string{"first 1 3 < ", "first 1 2 < "}, stories(get[page[version]](e, "/routes/versions?family=vpnv4&nlri=10.2.0.0/16").Items))
	assert.Equal(t, []string{"first 1 2 < "}, stories(get[page[version]](e, "/routes/versions?family=vpnv4&nlri=10.2.0.0/16&rd=1:1").Items))
}

// Routes of a session that ends go at the same moment.
func TestVersionsOfOneMomentArePaged(t *testing.T) {
	e, at := setup(t), time.Now().Add(-time.Hour)
	const p = "20.1.0.0/16"
	id := func(n uint32) testdb.Option { return func(r *pb.Route, _ *pb.Attributes) { r.PathId = n } }
	e.feed.Announce(at, "ipv4-unicast", "", p, testdb.Path("1 2", 1, 2), id(1))
	e.feed.Announce(at.Add(time.Minute), "ipv4-unicast", "", p, testdb.Path("1 3", 1, 3), id(2))
	end := uint64(at.Add(2 * time.Minute).UnixNano())
	require.NoError(t, e.routes.Sweep(t.Context(), []routestore.Sweep{{Collector: "col-1", PeerID: "p1", Before: 2, Seq: end}}, false))
	var all, ids []string
	before := ""
	for range 6 {
		vs := get[page[version]](e, "/routes/versions?limit=1&family=ipv4-unicast&nlri="+p+"&before="+before).Items
		if len(vs) == 0 {
			break
		}
		before = vs[0].ID
		all, ids = append(all, vs[0].String()), append(ids, before)
	}
	assert.ElementsMatch(t, []string{"withdrawn  < 1 3", "withdrawn  < 1 2", "first 1 3 < ", "first 1 2 < "}, all)
	slices.Sort(ids)
	assert.Len(t, slices.Compact(ids), 4)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/routes/versions?family=ipv4-unicast&nlri="+p+"&before=x", nil).Code)
}

func TestOwnersOfAddresses(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "old", BootID: 1}))
	e.peer("a", "10.0.0.1", "", func(p *metastore.Peer) { p.BGPID, p.Addresses = "10.9.9.9", []string{"10.255.0.1", "2001:db8::1"} })
	e.peer("b", "10.0.0.2", "", func(p *metastore.Peer) {
		p.Source, p.Address, p.ASN, p.BGPID = "bmp", "10.0.0.1", 65000, "10.8.8.8" // The neighbor's own ID.
	})
	e.peer("c", "10.0.0.3", "", func(p *metastore.Peer) { p.Collector = "old" })
	require.NoError(t, e.meta.RevokeCollector(t.Context(), "old"))
	type owner struct{ Address, Router string }
	want := []owner{{"10.0.0.1", "a"}, {"10.255.0.1", "a"}, {"10.9.9.9", "a"}, {"2001:db8::1", "a"}}
	assert.Equal(t, want, get[page[owner]](e, "/routers/owners?address=2001:db8::1,10.255.0.1,10.9.9.9,10.0.0.1,10.8.8.8,10.0.0.3,10.7.7.7").Items)
	type collector struct {
		ID       string
		Sessions int
	}
	assert.ElementsMatch(t, []collector{{"col-1", 2}, {"old", 0}}, get[page[collector]](e, "/collectors").Items)
}

func TestRoutersAreNamed(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	e.peer("localhost", "10.0.0.1", "", nil)
	put := func(role auth.Role, body string) int {
		return e.as(role, "PUT", "/routers/names", json.RawMessage(body)).Code
	}
	assert.Equal(t, 403, put(auth.Viewer, `{"names":[{"address":"10.0.0.1","name":"ber-pe1"}]}`))
	assert.Equal(t, 204, put(auth.Operator, `{"names":[{"address":"10.0.0.1","name":" ber-pe1 "}]}`))
	assert.Equal(t, []string{"ber-pe1"}, names(get[routerPage](e, "/routers").Items))
	assert.Equal(t, "localhost", get[page[metastore.Peer]](e, "/peers?router=ber-pe1").Items[0].Reported)
	for _, bad := range []string{
		`{"names":[]}`, `{"names":[{"address":"x","name":"a"}]}`, `{"names":[{"address":"10.0.0.1","name":"a\u0007b"}]}`,
		`{"names":[{"address":"10.0.0.1","name":"ber\u202e1ep"}]}`, `{"names":[{"address":"10.0.0.1","name":"ber\u200b-pe1"}]}`,
		`{"names":[{"address":"10.0.0.1","name":"core \"old\""}]}`,
		`{"names":[{"address":"fe80::1%any text","name":"a"}]}`,
		`{"names":[{"address":"10.0.0.1","name":"a"},{"address":"10.0.0.1","name":"b"}]}`,
	} {
		assert.Equal(t, 422, put(auth.Operator, bad), bad)
	}
	assert.Equal(t, 204, put(auth.Operator, `{"names":[{"address":"10.0.0.1","name":""}]}`))
	assert.Equal(t, []string{"localhost"}, names(get[routerPage](e, "/routers").Items))
	assert.Contains(t, e.as(auth.Admin, "GET", "/audit", nil).Body.String(), "router.name")
}

func TestWhatRoutersCount(t *testing.T) {
	e := setup(t)
	at := time.Now().Add(-time.Hour)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	e.peer("a", "10.0.0.1", "", func(p *metastore.Peer) {
		p.RouterName, p.Source, p.Description, p.Software, p.Since = "r1", "bmp", "Transit", "FRRouting 10.4.1", at
	})
	e.peer("b", "10.0.0.2", "", func(p *metastore.Peer) { p.Source = "bmp" })
	held := uint64(7)
	save := func(at time.Time) {
		t.Helper()
		require.NoError(t, e.routes.SaveRouterCounts(t.Context(), "col-1", uint64(at.UnixNano()), []routestore.RouterCount{
			{PeerID: "a", Kind: "table", Value: 9, Held: &held}, {PeerID: "a", Kind: "rejected", Value: 3}, {PeerID: "b", Kind: "rejected", Value: 4}}))
	}
	ask := func() api.PeerInfo {
		t.Helper()
		ps := get[page[api.PeerInfo]](e, "/peers?router=r1").Items
		require.Len(t, ps, 1)
		return ps[0]
	}
	assert.Equal(t, "Transit", ask().Description)
	assert.Equal(t, "FRRouting 10.4.1", ask().Software)
	save(at.Add(-time.Minute))
	assert.Nil(t, ask().Counted, "an earlier session counted this")
	save(at.Add(time.Minute))
	got := ask().Counted
	require.NotNil(t, got)
	assert.WithinDuration(t, at.Add(time.Minute), got.At, time.Second)
	assert.Equal(t, []routestore.RouterCount{{Kind: "rejected", Value: 3}, {Kind: "table", Value: 9, Held: &held}}, got.Counts)
	assert.Nil(t, get[page[api.PeerInfo]](e, "/peers").Items[0].Counted, "only for one router")
}

func TestStatisticsOfOneRouter(t *testing.T) {
	e := setup(t)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	now := time.Now()
	e.peer("p1", "10.0.0.1", "", func(p *metastore.Peer) { p.RouterName, p.Source = "rr1", "bmp" })
	e.peer("p2", "10.0.0.2", "", func(p *metastore.Peer) { p.RouterName, p.Source = "rr1-old", "bmp" })
	require.NoError(t, e.meta.PeerDown(t.Context(), &metastore.Peer{Collector: "col-1", ID: "p2", SessionID: 1}, now, "gone"))
	for i := range 4 {
		at := now.Add(-time.Duration(10-i) * time.Minute)
		e.feed.Announce(at, "ipv4-unicast", "", "20.0.0.0/8")
		e.feed.Withdraw(at.Add(time.Second), "ipv4-unicast", "", "20.0.0.0/8")
		require.NoError(t, e.routes.SaveRouterCounts(t.Context(), "col-1", uint64(at.UnixNano()), []routestore.RouterCount{
			{PeerID: "p1", Kind: "rejected", Value: uint64(i)}, {PeerID: "p2", Kind: "rejected", Value: uint64(100 * i)}}))
	}
	e.feed.Announce(now.Add(-time.Minute), "ipv4-unicast", "", "20.0.0.0/8")
	testdb.Sample(t, e.routes, now, nil)

	sum := func(path string) (n uint64) {
		t.Helper()
		for _, x := range get[page[routestore.ChurnPoint]](e, path).Items {
			n += x.Announces
		}
		return n
	}
	assert.Equal(t, uint64(5), sum("/analytics/churn?router=rr1"))
	assert.Zero(t, sum("/analytics/churn?router=rr1-old"))
	assert.Zero(t, sum("/analytics/churn?router=nobody"), "not that of all routers")
	assert.NotEmpty(t, get[page[routestore.SizePoint]](e, "/analytics/sizes?router=rr1").Items)
	assert.Empty(t, get[page[routestore.SizePoint]](e, "/analytics/sizes?router=rr1-old").Items)
	assert.Len(t, get[page[routestore.Flapper]](e, "/analytics/flapping?router=rr1").Items, 1)
	assert.Empty(t, get[page[routestore.Flapper]](e, "/analytics/flapping?router=nobody").Items)

	drops := func(query string) (n uint64) {
		t.Helper()
		for _, x := range get[page[routestore.DropPoint]](e, "/analytics/drops?"+query).Items {
			n += x.Rejected
		}
		return n
	}
	assert.Equal(t, uint64(3), drops("router=rr1"))
	assert.Equal(t, uint64(300), drops("router=rr1-old"))
	assert.Equal(t, uint64(3), drops("router=rr1&collector=col-1&peer_id=p1"))
	assert.Zero(t, drops("router=rr1&collector=col-1&peer_id=p2"), "of another router")
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/analytics/drops", nil).Code)

	assert.Len(t, get[page[metastore.PeerEvent]](e, "/peers/events?router=rr1").Items, 1, "not those of rr1-old")
	assert.Len(t, get[page[metastore.PeerEvent]](e, "/peers/events?router=rr1-old&q=gone").Items, 1)
}
