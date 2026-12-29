package jobs_test

import (
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// After a collector lost its connections, thousands of tables return at once,
// and most of them miss a few routes. A real session loss waits for them.
func TestManyTablesMissRoutes(t *testing.T) {
	const n = 2500
	ctx := t.Context()
	routes, meta := testdb.Routes(t), testdb.Meta(t)
	r := &jobs.Runner{Routes: routes, Meta: meta, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	at := time.Now().Add(-time.Hour)
	b := &pb.Batch{BootId: 1, Seq: 1}
	for i := range n {
		id := fmt.Sprint("peer", i)
		b.Peers = append(b.Peers, &pb.Peer{Id: id, SessionId: uint64(at.UnixNano())})
		for _, nlri := range []string{"10.1.0.0/16", "10.2.0.0/16"} {
			b.Routes = append(b.Routes, &pb.Route{Seq: uint64(at.UnixNano()), Peer: uint32(i), Family: "ipv4-unicast", Nlri: nlri})
		}
		require.NoError(t, meta.QueueMissing(ctx, "col-1", id, time.Now().UnixNano(),
			[]uint64{xxhash.Sum64(binary.BigEndian.AppendUint32([]byte("ipv4-unicast||10.1.0.0/16"), 0))}))
	}
	b.Attributes = []*pb.Attributes{{}}
	require.NoError(t, routes.Insert(ctx, "col-1", b, nil))
	began := time.Now()
	require.NoError(t, r.Withdraw(ctx, time.Now()))
	t.Log("took", time.Since(began))
	assert.Less(t, time.Since(began), 20*time.Second, "one statement for each few of them is too slow")
	left, _, err := routes.Routes(ctx, &routestore.Filter{}, "", 2*n)
	require.NoError(t, err)
	assert.Len(t, left, n)
	ms, err := meta.Missing(ctx, 1, 1)
	require.NoError(t, err)
	assert.Empty(t, ms)
}
