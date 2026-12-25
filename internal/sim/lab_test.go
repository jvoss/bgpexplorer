package sim_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/collector"
	"github.com/jvoss/bgpexplorer/internal/sim"
)

func TestLabWritesUsableFiles(t *testing.T) {
	lab := sim.Lab{Dir: t.TempDir(), Server: "server:7443", Fleet: 300}
	require.NoError(t, lab.Write())
	require.NoError(t, lab.Write(), "starting the lab again keeps its certificates")
	first, err := collector.LoadConfig(filepath.Join(lab.Dir, "edge-1.yaml"))
	require.NoError(t, err)
	assert.Len(t, first.BGP.Neighbors, 9, "seven static routers and two ranges")
	assert.Len(t, first.BMP.Routers, 2)
	second, err := collector.LoadConfig(filepath.Join(lab.Dir, "edge-2.yaml"))
	require.NoError(t, err)
	assert.Len(t, second.BGP.Neighbors, 7, "only the redundant sessions")
	sc, err := first.Speaker()
	require.NoError(t, err)
	for i := range lab.Fleet {
		name, _ := sim.FleetRouter(i)
		assert.NotEmpty(t, sc.Neighbors[8].Places.Find(sim.FleetSource(i)), name)
	}
	assert.Error(t, sim.Lab{Dir: "/proc/nope"}.Write())
}
