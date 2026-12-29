package routestore_test

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// key is how the collector names a route.
func key(family, rd, nlri string, path uint32) uint64 {
	return xxhash.Sum64(binary.BigEndian.AppendUint32([]byte(family+"|"+rd+"|"+nlri), path))
}

func TestMissingRoutes(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-time.Minute)
	other := &pb.Peer{Id: "peer-b", Router: "10.0.0.2", SessionId: 100}
	var keys []uint64
	for i, family := range bgpdecode.AllFamilies() {
		for _, rd := range []string{"", "65000:1", "4200000000:7"} {
			for _, path := range []uint32{0, 7, 1 << 31} {
				with := func(r *pb.Route, _ *pb.Attributes) { r.PathId = path }
				f.put(at, peerA, family, rd, "gone's \\ way", false, with)
				keys = append(keys, key(family, rd, "gone's \\ way", path))
				if i == 0 {
					f.put(at, peerA, family, rd, "stays", false, with)
					f.put(at, other, family, rd, "gone's \\ way", false, with)
				}
			}
		}
	}
	require.Greater(t, len(keys), 60)
	keys = append(keys, 12345) // It is not here any more.
	seq := uint64(time.Now().UnixNano())
	ask := []routestore.Missing{{Collector: "col-1", PeerID: "peer-a", Seq: seq, Keys: keys[:9]}, {Collector: "col-1", PeerID: "peer-a", Seq: seq + 1000, Keys: keys[9:]}}
	for range 2 {
		require.NoError(t, s.Missing(t.Context(), ask, false))
	}
	left := list(t, s, routestore.Filter{})
	assert.Len(t, left, 18)
	for i := range left {
		assert.True(t, left[i].NLRI == "stays" || left[i].PeerID == "peer-b")
	}
	h, err := s.History(t.Context(), &routestore.Filter{NLRI: "gone's \\ way", PeerID: "peer-a"}, at.Add(-time.Hour), time.Now().Add(time.Hour), 0, 0, 1000)
	require.NoError(t, err)
	n := 0
	for i := range h {
		if h[i].Kind == "withdraw" {
			n++
			assert.Zero(t, h[i].SessionID, "the router dropped it, so rules must see it")
			assert.WithinDuration(t, time.Unix(0, int64(seq)), h[i].Time, time.Millisecond)
		}
	}
	assert.Equal(t, len(keys)-1, n, "one each, also when asked twice")

	f.put(time.Now().Add(time.Second), peerA, "ipv4-unicast", "", "gone's \\ way", false)
	require.NoError(t, s.Missing(t.Context(), ask, false))
	assert.Len(t, list(t, s, routestore.Filter{}), 19, "it came back after that")
	require.NoError(t, s.Missing(t.Context(), nil, false))
}

// Another collector still sees these, so history must not say that they went.
func TestMissingRoutesOfAStandby(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-time.Minute)
	f.put(at, peerA, "ipv4-unicast", "", "203.0.113.0/24", false)
	require.NoError(t, s.Missing(t.Context(), []routestore.Missing{{Collector: "col-1", PeerID: "peer-a", Seq: uint64(time.Now().UnixNano()), Keys: []uint64{key("ipv4-unicast", "", "203.0.113.0/24", 0)}}}, true))
	assert.Empty(t, list(t, s, routestore.Filter{}))
	h, err := s.History(t.Context(), &routestore.Filter{}, at.Add(-time.Hour), time.Now().Add(time.Hour), 0, 0, 10)
	require.NoError(t, err)
	assert.Len(t, h, 1)
}

// Rows of a session that goes on with a table belong to that table.
func TestRowsBelongToTheirTable(t *testing.T) {
	s := testdb.Routes(t)
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-time.Minute)
	f.put(at, peerA, "ipv4-unicast", "", "203.0.113.0/24", false)
	next := &pb.Peer{Id: "peer-a", Router: "10.0.0.1", SessionId: 900, TableId: peerA.GetSessionId()}
	f.put(at.Add(time.Second), next, "ipv4-unicast", "", "198.51.100.0/24", false)
	for _, r := range list(t, s, routestore.Filter{}) {
		assert.Equal(t, peerA.GetSessionId(), r.SessionID)
	}
}

// Destinations names the views of a destination only if all of them are away.
func TestDestinationsOfAwayViews(t *testing.T) {
	s := testdb.Routes(t)
	at := time.Now().Add(-time.Hour)
	f := &testdb.Feed{T: t, Store: s}
	for id, nlris := range map[string][]string{"p1": {"20.1.0.0/16", "20.2.0.0/16"}, "p2": {"20.1.0.0/16", "20.3.0.0/16"}} {
		f.Peer = &pb.Peer{Id: id, RouterName: id, SessionId: 1}
		for _, n := range nlris {
			f.Announce(at, "ipv4-unicast", "", n)
		}
	}
	look := func(f *routestore.Filter) map[string]int {
		ds, _, err := s.Destinations(t.Context(), f, "", 10)
		require.NoError(t, err)
		out := map[string]int{}
		for i := range ds {
			out[ds[i].NLRI] = len(ds[i].Away)
		}
		return out
	}
	p1, p2 := routestore.View{Collector: "col-1", PeerID: "p1"}, routestore.View{Collector: "col-1", PeerID: "p2"}
	for _, when := range []time.Time{{}, time.Now().Add(-time.Minute)} {
		assert.Equal(t, map[string]int{"20.1.0.0/16": 0, "20.2.0.0/16": 0, "20.3.0.0/16": 0}, look(&routestore.Filter{At: when}))
		assert.Equal(t, map[string]int{"20.1.0.0/16": 0, "20.2.0.0/16": 1, "20.3.0.0/16": 0}, look(&routestore.Filter{At: when, Away: []routestore.View{p1}}))
		assert.Equal(t, map[string]int{"20.1.0.0/16": 2, "20.2.0.0/16": 1, "20.3.0.0/16": 1}, look(&routestore.Filter{At: when, Away: []routestore.View{p1, p2}}))
	}
}
