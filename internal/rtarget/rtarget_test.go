package rtarget_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/rtarget"
)

func TestParseTrimsSpace(t *testing.T) {
	got, err := rtarget.Parse(" target:65000:100 ")
	require.NoError(t, err)
	assert.Equal(t, "65000:100", got)
}

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"65000:100": "65000:100", "RT:65000:4294967295": "65000:4294967295",
		"65000L:100": "65000L:100", "4200000000:7": "4200000000:7", "1.10:7": "65546:7", "0.65000:9": "65000:9",
		"10.0.0.1:65535": "10.0.0.1:65535", "065000:0100": "65000:100",
	} {
		got, err := rtarget.Parse(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "65000", "65000:", ":1", "a:1", "65000:1:2", "4200000000:65536", "65000L:65536",
		"10.0.0.1:65536", "10.0.0.300:1", "65000:-1", "70000.1:1", "4294967296:1", "' OR 1=1:1"} {
		_, err := rtarget.Parse(in)
		require.Error(t, err, in)
	}
}

func TestParseASN(t *testing.T) {
	for in, want := range map[string]uint32{"65000": 65000, "AS13335": 13335, "as1.10": 65546} {
		got, err := rtarget.ParseASN(in)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := rtarget.ParseASN("AS")
	require.Error(t, err)
}
