package speaker

import (
	"fmt"
	"net/netip"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNoIPv6(t *testing.T) {
	all, one := netip.MustParseAddrPort("[::]:179"), netip.MustParseAddrPort("[2001:db8::1]:179")
	assert.True(t, noIPv6(all, fmt.Errorf("listen: %w", syscall.EAFNOSUPPORT)))
	assert.False(t, noIPv6(one, syscall.EADDRNOTAVAIL), "somebody asked for this address")
	assert.False(t, noIPv6(all, syscall.EADDRINUSE))
	assert.False(t, noIPv6(all, nil))
}
