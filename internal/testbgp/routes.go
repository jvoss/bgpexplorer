// Package testbgp provides real BGP peers and a catalog of routes for tests.
package testbgp

import (
	"net"
	"net/netip"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
)

// Case is one route with the canonical form the decoder must produce.
type Case struct {
	Name    string
	Family  bgp.Family
	NLRI    bgp.NLRI
	Attrs   []bgp.PathAttributeInterface // Beyond origin, path and next hop.
	NextHop string

	WantNLRI   string
	WantRD     string
	WantLabels []uint32
}

// Must unwraps constructors that cannot fail for literal input.
func Must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// RT builds a transitive two-octet-AS route target.
func RT(as uint16, n uint32) bgp.ExtendedCommunityInterface {
	return bgp.NewTwoOctetAsSpecificExtended(bgp.EC_SUBTYPE_ROUTE_TARGET, as, n, true)
}

// ExtComms wraps extended communities in their attribute.
func ExtComms(c ...bgp.ExtendedCommunityInterface) bgp.PathAttributeInterface {
	return bgp.NewPathAttributeExtendedCommunities(c)
}

// ESI is a type 0 segment identifier used across the EVPN cases.
var ESI = bgp.EthernetSegmentIdentifier{Type: bgp.ESI_ARBITRARY, Value: []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99}}

const esiText = "00:11:22:33:44:55:66:77:88:99"

// Cases covers every supported family and EVPN route type, RD encoding and
// label interpretation.
func Cases() []Case {
	rd0 := bgp.NewRouteDistinguisherTwoOctetAS(65000, 100)
	rd1 := Must(bgp.NewRouteDistinguisherIPAddressAS(netip.MustParseAddr("10.255.0.1"), 200))
	rd2 := bgp.NewRouteDistinguisherFourOctetAS(4200000001, 300)
	rd2small := bgp.NewRouteDistinguisherFourOctetAS(65000, 100)
	single := bgp.EthernetSegmentIdentifier{Type: bgp.ESI_ARBITRARY, Value: make([]byte, 9)}
	vxlan := bgp.NewEncapExtended(bgp.TUNNEL_TYPE_VXLAN)
	pfx := netip.MustParsePrefix
	ip := netip.MustParseAddr
	const mac = "00:50:56:aa:bb:cc"
	const pe4, pe6 = "10.255.0.1", "2001:db8:ffff::1"

	return []Case{
		{Name: "ipv4 unicast", Family: bgp.RF_IPv4_UC, NLRI: Must(bgp.NewIPAddrPrefix(pfx("203.0.113.0/24"))), NextHop: pe4,
			WantNLRI: "203.0.113.0/24"},
		{Name: "ipv4 default", Family: bgp.RF_IPv4_UC, NLRI: Must(bgp.NewIPAddrPrefix(pfx("0.0.0.0/0"))), NextHop: pe4,
			WantNLRI: "0.0.0.0/0"},
		{Name: "ipv6 unicast", Family: bgp.RF_IPv6_UC, NLRI: Must(bgp.NewIPAddrPrefix(pfx("2001:db8:1::/48"))), NextHop: pe6,
			WantNLRI: "2001:db8:1::/48"},
		{Name: "ipv4 labeled", Family: bgp.RF_IPv4_MPLS, NextHop: pe4,
			NLRI:     Must(bgp.NewLabeledIPAddrPrefix(pfx("10.255.0.9/32"), *bgp.NewMPLSLabelStack(24001))),
			WantNLRI: "10.255.0.9/32", WantLabels: []uint32{24001}},
		{Name: "ipv6 labeled", Family: bgp.RF_IPv6_MPLS, NextHop: pe6,
			NLRI:     Must(bgp.NewLabeledIPAddrPrefix(pfx("2001:db8:ffff::9/128"), *bgp.NewMPLSLabelStack(24002))),
			WantNLRI: "2001:db8:ffff::9/128", WantLabels: []uint32{24002}},
		{Name: "vpnv4 rd type 0", Family: bgp.RF_IPv4_VPN, NextHop: pe4, Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 100))},
			NLRI:     Must(bgp.NewLabeledVPNIPAddrPrefix(pfx("10.1.0.0/16"), *bgp.NewMPLSLabelStack(100), rd0)),
			WantNLRI: "10.1.0.0/16", WantRD: "65000:100", WantLabels: []uint32{100}},
		{Name: "vpnv4 rd type 1", Family: bgp.RF_IPv4_VPN, NextHop: pe4, Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 100))},
			NLRI:     Must(bgp.NewLabeledVPNIPAddrPrefix(pfx("10.1.0.0/16"), *bgp.NewMPLSLabelStack(101), rd1)),
			WantNLRI: "10.1.0.0/16", WantRD: "10.255.0.1:200", WantLabels: []uint32{101}},
		{Name: "vpnv4 rd type 2", Family: bgp.RF_IPv4_VPN, NextHop: pe4, Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 100))},
			NLRI:     Must(bgp.NewLabeledVPNIPAddrPrefix(pfx("10.1.0.0/16"), *bgp.NewMPLSLabelStack(102), rd2)),
			WantNLRI: "10.1.0.0/16", WantRD: "4200000001:300", WantLabels: []uint32{102}},
		{Name: "vpnv4 rd type 2 with a small ASN", Family: bgp.RF_IPv4_VPN, NextHop: pe4, Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 100))},
			NLRI:     Must(bgp.NewLabeledVPNIPAddrPrefix(pfx("10.1.0.0/16"), *bgp.NewMPLSLabelStack(103), rd2small)),
			WantNLRI: "10.1.0.0/16", WantRD: "65000L:100", WantLabels: []uint32{103}},
		{Name: "vpnv6", Family: bgp.RF_IPv6_VPN, NextHop: pe6, Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 100))},
			NLRI:     Must(bgp.NewLabeledVPNIPAddrPrefix(pfx("2001:db8:a::/48"), *bgp.NewMPLSLabelStack(104), rd0)),
			WantNLRI: "2001:db8:a::/48", WantRD: "65000:100", WantLabels: []uint32{104}},
		{Name: "vpls", Family: bgp.RF_VPLS, NextHop: pe4, NLRI: bgp.NewVPLSNLRI(rd0, 5, 1, 8, 800000),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(RT(65000, 500))},
			WantNLRI: "ve:5:1:8", WantRD: "65000:100", WantLabels: []uint32{800000}},
		{Name: "evpn type 1 auto-discovery", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI:     bgp.NewEVPNEthernetAutoDiscoveryRoute(rd1, ESI, 0, 0),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(RT(65000, 10010), vxlan, bgp.NewESILabelExtended(0, false))},
			WantNLRI: "[1]:[" + esiText + "]:[0]", WantRD: "10.255.0.1:200", WantLabels: []uint32{0}},
		{Name: "evpn type 2 mac only, vxlan", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI:     Must(bgp.NewEVPNMacIPAdvertisementRoute(rd1, single, 0, mac, netip.Addr{}, []uint32{10010})),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(RT(65000, 10010), vxlan)},
			WantNLRI: "[2]:[0]:[48]:[" + mac + "]", WantRD: "10.255.0.1:200", WantLabels: []uint32{10010}},
		{Name: "evpn type 2 mac and ipv4, symmetric irb", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI: Must(bgp.NewEVPNMacIPAdvertisementRoute(rd1, ESI, 0, mac, ip("10.1.1.10"), []uint32{10010, 50001})),
			Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 10010), RT(65000, 50001), vxlan,
				&bgp.RouterMacExtended{Mac: Must(net.ParseMAC("52:54:00:00:00:01"))}, bgp.NewMacMobilityExtended(3, false))},
			WantNLRI: "[2]:[0]:[48]:[" + mac + "]:[32]:[10.1.1.10]", WantRD: "10.255.0.1:200", WantLabels: []uint32{10010, 50001}},
		{Name: "evpn type 2 mac and ipv6, mpls", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI:     Must(bgp.NewEVPNMacIPAdvertisementRoute(rd0, single, 100, mac, ip("2001:db8:1::10"), []uint32{24010<<4 | 1})),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(RT(65000, 10010))},
			WantNLRI: "[2]:[100]:[48]:[" + mac + "]:[128]:[2001:db8:1::10]", WantRD: "65000:100", WantLabels: []uint32{24010}},
		{Name: "evpn type 3 inclusive multicast", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI: Must(bgp.NewEVPNMulticastEthernetTagRoute(rd1, 0, ip(pe4))),
			Attrs: []bgp.PathAttributeInterface{ExtComms(RT(65000, 10010), vxlan),
				bgp.NewPathAttributePmsiTunnel(bgp.PMSI_TUNNEL_TYPE_INGRESS_REPL, false, 10010, Must(bgp.NewIngressReplTunnelID(ip(pe4))))},
			WantNLRI: "[3]:[0]:[32]:[10.255.0.1]", WantRD: "10.255.0.1:200"},
		{Name: "evpn type 4 ethernet segment", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI:     Must(bgp.NewEVPNEthernetSegmentRoute(rd1, ESI, ip(pe4))),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(&bgp.ESImportRouteTarget{ESImport: Must(net.ParseMAC("11:22:33:44:55:66"))})},
			WantNLRI: "[4]:[" + esiText + "]:[32]:[10.255.0.1]", WantRD: "10.255.0.1:200"},
		{Name: "evpn type 5 ipv4 prefix", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI:     Must(bgp.NewEVPNIPPrefixRoute(rd1, single, 0, 24, ip("10.50.0.0"), ip("0.0.0.0"), 50001)),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(RT(65000, 50001), vxlan)},
			WantNLRI: "[5]:[0]:[24]:[10.50.0.0]", WantRD: "10.255.0.1:200", WantLabels: []uint32{50001}},
		{Name: "evpn type 5 ipv6 prefix with gateway", Family: bgp.RF_EVPN, NextHop: pe4,
			NLRI:     Must(bgp.NewEVPNIPPrefixRoute(rd1, single, 0, 64, ip("2001:db8:50::"), ip("2001:db8:1::1"), 50001)),
			Attrs:    []bgp.PathAttributeInterface{ExtComms(RT(65000, 50001), vxlan)},
			WantNLRI: "[5]:[0]:[64]:[2001:db8:50::]", WantRD: "10.255.0.1:200", WantLabels: []uint32{50001}},
	}
}

// Path returns the base attributes shared by the cases.
func Path(asns ...uint32) []bgp.PathAttributeInterface {
	attrs := []bgp.PathAttributeInterface{bgp.NewPathAttributeOrigin(bgp.BGP_ORIGIN_ATTR_TYPE_IGP)}
	var segs []bgp.AsPathParamInterface
	if len(asns) > 0 {
		segs = append(segs, bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_SEQ, asns))
	}
	return append(attrs, bgp.NewPathAttributeAsPath(segs), bgp.NewPathAttributeLocalPref(100))
}
