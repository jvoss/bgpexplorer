package routestore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func number(t *testing.T, conn driver.Conn, sql string) (n uint64) {
	t.Helper()
	require.NoError(t, conn.QueryRow(t.Context(), sql).Scan(&n))
	return n
}

// A server that stops, or a database that fails, leaves half a snapshot. In a
// large network these would fill the disk.
func TestUnfinishedSnapshotsGo(t *testing.T) {
	s := testdb.Routes(t)
	conn := s.Conn()
	f := &feeder{t: t, s: s}
	now := time.Now()
	for i := range 3 {
		f.put(now.Add(-72*time.Hour), peerA, "ipv4-unicast", "", fmt.Sprintf("20.%d.0.0/16", i), false)
	}
	require.NoError(t, s.Keyframe(t.Context(), now.Add(-48*time.Hour), nil))
	for _, ago := range []int{0, 24} { // Today's and yesterday's never finished.
		require.NoError(t, conn.Exec(t.Context(), fmt.Sprintf("INSERT INTO route_snapshots (taken, full, family, nlri) SELECT now64(6) - INTERVAL %d HOUR, 1, 'ipv4-unicast', toString(number) FROM numbers(50)", ago)))
	}
	// Those of a single peer belong to no full one.
	require.NoError(t, conn.Exec(t.Context(), "INSERT INTO route_snapshots (taken, full, family, nlri) SELECT now64(6), 0, 'ipv4-unicast', 'x'"))
	require.NoError(t, s.Keyframe(t.Context(), now, nil))
	assert.EqualValues(t, 6, number(t, conn, "SELECT count() FROM route_snapshots WHERE full = 1"), "two complete ones")
	assert.EqualValues(t, 1, number(t, conn, "SELECT count() FROM route_snapshots WHERE full = 0"))
	assert.EqualValues(t, 3, number(t, conn, "SELECT argMax(rows, ts) FROM keyframes"))
}

// Writing a table again takes over an hour for a billion routes, so it has to
// be worth it.
func TestCompactOnlyWhereItHelps(t *testing.T) {
	s := testdb.Routes(t)
	conn := s.Conn()
	f := &feeder{t: t, s: s}
	at := time.Now().Add(-time.Hour)
	for i := range 20 {
		for _, family := range []string{"ipv4-unicast", "vpnv4"} {
			f.put(at, peerA, family, "", fmt.Sprintf("20.%d.0.0/16", i), false)
		}
	}
	f.put(at.Add(time.Minute), peerA, "ipv4-unicast", "", "20.0.0.0/16", true)
	for i := range 5 {
		f.put(at.Add(time.Minute), peerA, "vpnv4", "", fmt.Sprintf("20.%d.0.0/16", i), true)
	}
	require.NoError(t, s.Compact(t.Context()))
	assert.EqualValues(t, 1, number(t, conn, "SELECT countIf(withdrawn = 1) FROM rib WHERE family = 'ipv4-unicast'"), "one in twenty costs nothing")
	assert.EqualValues(t, 0, number(t, conn, "SELECT countIf(withdrawn = 1) FROM rib WHERE family = 'vpnv4'"))
	assert.EqualValues(t, 15, number(t, conn, "SELECT count() FROM rib FINAL WHERE family = 'vpnv4'"))
}
