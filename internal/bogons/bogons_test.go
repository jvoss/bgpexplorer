package bogons_test

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bogons"
)

func TestSet(t *testing.T) {
	var s bogons.Set
	p := netip.MustParsePrefix
	_, ok := s.Covering(p("5.5.5.0/24"))
	assert.False(t, ok)
	assert.Zero(t, s.Len())
	require.NoError(t, s.Load(strings.NewReader("# updated today\n5.5.0.0/16\n"), strings.NewReader("2a00::/16 # v6\n")))
	assert.Equal(t, 2, s.Len())
	by, ok := s.Covering(p("5.5.5.0/24"))
	assert.True(t, ok)
	assert.Equal(t, p("5.5.0.0/16"), by)
	_, ok = s.Covering(p("5.0.0.0/8"))
	assert.False(t, ok, "only a part is unassigned")
	_, ok = s.Covering(p("2a00:1::/32"))
	assert.True(t, ok)
	_, ok = s.Covering(netip.Prefix{})
	assert.False(t, ok)
	for _, bad := range []string{"", "x", "0.0.0.0/0", strings.Repeat("a", 1<<20)} {
		require.Error(t, s.Load(strings.NewReader(bad)))
	}
	assert.Equal(t, 2, s.Len(), "a bad list changes nothing")
}
