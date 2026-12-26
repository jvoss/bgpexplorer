package jobs_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func TestRoutersAreRenamed(t *testing.T) {
	ctx, routes, meta := t.Context(), testdb.Routes(t), testdb.Meta(t)
	r := &jobs.Runner{Routes: routes, Meta: meta, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	old := time.Now().Add(-time.Hour)
	require.NoError(t, meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	up := func(id, router, reported string, at time.Time) {
		require.NoError(t, meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: id, Source: "bgp", Router: router, RouterName: reported, Families: []string{}, Since: at, SessionID: at.UnixNano()}))
	}
	feed := &testdb.Feed{T: t, Store: routes}
	// Two routers that both call themselves localhost.
	for i, router := range []string{"10.0.0.1", "10.0.0.2"} {
		id := []string{"a", "b"}[i]
		up(id, router, "localhost", old)
		feed.Peer = &pb.Peer{Id: id, Source: "bgp", Router: router, RouterName: "localhost", SessionId: 1, Rib: "adj-in-pre"}
		feed.Announce(old, "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("1 2", 1, 2))
		feed.Announce(old.Add(time.Minute), "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("1 3", 1, 3))
	}
	require.NoError(t, routes.Keyframe(ctx, old.Add(2*time.Minute), nil))
	names := func() (peers, live, past, events []string) {
		ps, err := meta.Peers(ctx)
		require.NoError(t, err)
		byAddress := func(list []string, router, name string) []string {
			list[map[string]int{"10.0.0.1": 0, "10.0.0.2": 1}[router]] = name
			return list
		}
		peers, live, past, events = make([]string, 2), make([]string, 2), make([]string, 2), make([]string, 2)
		for i := range ps {
			byAddress(peers, ps[i].Router, ps[i].RouterName)
			assert.Equal(t, "localhost", ps[i].Reported)
		}
		for at, list := range map[time.Time][]string{{}: live, old.Add(3 * time.Minute): past} {
			rs, _, err := routes.Routes(ctx, &routestore.Filter{At: at}, "", 10)
			require.NoError(t, err)
			for i := range rs {
				byAddress(list, rs[i].Router, rs[i].RouterName)
			}
		}
		es, err := routes.History(ctx, &routestore.Filter{}, old.Add(-time.Minute), time.Now(), 0, 0, 10)
		require.NoError(t, err)
		for i := range es {
			byAddress(events, es[i].Router, es[i].RouterName)
		}
		return
	}
	const odd = `ber-pe1 'x' \ "y" ß`
	require.NoError(t, meta.NameRouters(ctx, []metastore.RouterName{{Router: "10.0.0.1", Name: odd}}))
	require.NoError(t, r.Rename(ctx, time.Now()))
	want := []string{odd, "localhost"}
	require.Eventually(t, func() bool {
		peers, live, past, events := names()
		return assert.ObjectsAreEqual([][]string{want, want, want, want}, [][]string{peers, live, past, events})
	}, 10*time.Second, 50*time.Millisecond, "everywhere, also in what was stored before")

	up("a", "10.0.0.1", "localhost", time.Now()) // A new session does not take the name away.
	peers, _, _, _ := names()
	assert.Equal(t, want, peers)
	given, err := meta.GivenNames(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"10.0.0.1": odd}, given)

	// Servers keep the names for a moment, so a second pass follows before it counts as done.
	left, err := meta.Renamed(ctx)
	require.NoError(t, err)
	assert.Len(t, left, 1)
	require.NoError(t, r.Rename(ctx, time.Now().Add(time.Minute)))
	left, err = meta.Renamed(ctx)
	require.NoError(t, err)
	assert.Empty(t, left)

	require.NoError(t, meta.NameRouters(ctx, []metastore.RouterName{{Router: "10.0.0.1"}}))
	require.NoError(t, r.Rename(ctx, time.Now().Add(time.Minute)))
	want = []string{"localhost", "localhost"}
	require.Eventually(t, func() bool {
		peers, live, past, events := names()
		return assert.ObjectsAreEqual([][]string{want, want, want, want}, [][]string{peers, live, past, events})
	}, 10*time.Second, 50*time.Millisecond, "back to what the router calls itself")
	given, err = meta.GivenNames(ctx)
	require.NoError(t, err)
	assert.Empty(t, given)
}
