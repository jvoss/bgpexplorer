package routestore_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// Changes are kept for a time. Snapshots still say what there was.
func TestVersionsAfterChangesWereDropped(t *testing.T) {
	const day = 24 * time.Hour
	ctx, s, now := t.Context(), testdb.Routes(t), time.Now()
	feed := &testdb.Feed{T: t, Store: s, Peer: &pb.Peer{Id: "p1", Source: "bgp", Router: "10.0.0.1", RouterName: "rr1", Address: "10.0.0.1", Asn: 65000, SessionId: 1, Rib: "adj-in-pre"}}
	feed.Announce(now.Add(-20*day), "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("1 2", 1, 2))
	require.NoError(t, s.Keyframe(ctx, now.Add(-2*day), nil))
	require.NoError(t, s.Conn().Exec(ctx, "TRUNCATE TABLE route_events"))
	feed.Announce(now.Add(-time.Hour), "ipv4-unicast", "", "20.1.0.0/16", testdb.Path("1 3", 1, 3))
	f := &routestore.Filter{Families: []string{"ipv4-unicast"}, NLRI: "20.1.0.0/16"}
	for _, from := range []time.Time{now.Add(-day), now.Add(-10 * day)} {
		vs, err := s.Versions(ctx, f, from, now, routestore.VersionID{}, false, 10)
		require.NoError(t, err)
		require.Len(t, vs, 1, "what was there all along is no change")
		assert.Equal(t, "changed", vs[0].Kind)
		require.NotNil(t, vs[0].Was)
		assert.Equal(t, "1 2", vs[0].Was.ASPath)
		assert.True(t, vs[0].AtLeast)
	}
}
