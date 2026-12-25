// Package bgpdecode turns BGP UPDATE messages into the flat route records that
// collectors ship upstream. Direct BGP sessions and BMP route monitoring share
// it, so a route looks the same however it was learned.
package bgpdecode

import (
	"fmt"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
)

// Family names used across the API, the database and collector configuration.
const (
	IPv4Unicast = "ipv4-unicast"
	IPv6Unicast = "ipv6-unicast"
	IPv4Labeled = "ipv4-labeled"
	IPv6Labeled = "ipv6-labeled"
	VPNv4       = "vpnv4"
	VPNv6       = "vpnv6"
	VPLS        = "l2vpn-vpls"
	EVPN        = "l2vpn-evpn"
)

var familyNames = map[bgp.Family]string{
	bgp.RF_IPv4_UC:   IPv4Unicast,
	bgp.RF_IPv6_UC:   IPv6Unicast,
	bgp.RF_IPv4_MPLS: IPv4Labeled,
	bgp.RF_IPv6_MPLS: IPv6Labeled,
	bgp.RF_IPv4_VPN:  VPNv4,
	bgp.RF_IPv6_VPN:  VPNv6,
	bgp.RF_VPLS:      VPLS,
	bgp.RF_EVPN:      EVPN,
}

// AllFamilies lists every supported family in display order.
func AllFamilies() []string {
	return []string{IPv4Unicast, IPv6Unicast, IPv4Labeled, IPv6Labeled, VPNv4, VPNv6, EVPN, VPLS}
}

// FamilyName returns the name of a supported family.
func FamilyName(f bgp.Family) (string, bool) {
	name, ok := familyNames[f]
	return name, ok
}

// ParseFamily converts a configured name to its AFI/SAFI pair.
func ParseFamily(name string) (bgp.Family, error) {
	for f, n := range familyNames {
		if n == name {
			return f, nil
		}
	}
	return 0, fmt.Errorf("unknown address family %q", name)
}
