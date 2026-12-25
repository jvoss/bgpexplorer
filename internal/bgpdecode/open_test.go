package bgpdecode_test

import (
	"encoding/hex"
	"testing"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
)

func TestRelaxOpen(t *testing.T) {
	// Sent by FRR 10.4.1 for its Loc-RIB, with an empty ADD-PATH capability.
	raw, err := hex.DecodeString("ffffffffffffffffffffffffffffffff00550104000000b400000000380202020002024600020641040000000002020600" +
		"0202450002024c000210490e0c6561646339653235646262310002044002c07802024700")
	require.NoError(t, err)
	_, err = bgp.ParseBGPMessage(raw)
	require.Error(t, err, "the workaround is still needed")
	bgpdecode.RelaxOpen(raw[bgp.BGP_HEADER_LENGTH:])
	_, err = bgp.ParseBGPMessage(raw)
	require.NoError(t, err)

	good := []byte{4, 0, 1, 0, 90, 1, 1, 1, 1, 8, 2, 6, 69, 4, 0, 1, 1, 3}
	same := append([]byte{}, good...)
	bgpdecode.RelaxOpen(good)
	assert.Equal(t, same, good)
}

func FuzzRelaxOpen(f *testing.F) {
	f.Add([]byte{4, 0, 1, 0, 90, 1, 1, 1, 1, 4, 2, 2, 69, 0})
	f.Add([]byte{4, 0, 1, 0, 90, 1, 1, 1, 1, 255, 255, 0, 4, 2, 0, 1, 69})
	f.Fuzz(func(_ *testing.T, b []byte) { bgpdecode.RelaxOpen(b) })
}
