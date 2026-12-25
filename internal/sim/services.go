package sim

import (
	"fmt"
	"iter"
	"net"
	"net/netip"
	"sync"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"

	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// Services holds the VPN and EVPN routes that the route reflector passes on.
type Services struct {
	mu     sync.RWMutex
	routes []Route
	named  map[string]int
}

func rt(n uint32) bgp.ExtendedCommunityInterface {
	return bgp.NewTwoOctetAsSpecificExtended(bgp.EC_SUBTYPE_ROUTE_TARGET, ASN, n, true)
}

// Catalog is the VRF list an operator would load. It leaves one route target
// out, for the interface to discover.
func Catalog() []metastore.VRF {
	t := func(ns ...int) []string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = fmt.Sprintf("%d:%d", ASN, n)
		}
		return out
	}
	return []metastore.VRF{
		{Name: "ACME-HUB", Customer: "Acme", Description: "Headquarters, sees every branch", Import: t(1001, 1002, 9000), Export: t(1001)},
		{Name: "ACME-BRANCH", Customer: "Acme", Description: "Branches, reach the hub only", Import: t(1001, 9000), Export: t(1002)},
		{Name: "GLOBEX", Customer: "Globex", Description: "Any-to-any VPN", Import: t(2001, 9000), Export: t(2001)},
		{Name: "INITECH", Customer: "Initech", Description: "Any-to-any VPN", Import: t(3001), Export: t(3001)},
		{Name: "SHARED-SERVICES", Customer: "Provider", Description: "DNS, NTP and monitoring", Import: t(1001, 1002, 2001, 9000), Export: t(9000)},
		{Name: "TENANT-BLUE", Customer: "Umbrella", Description: "Data center tenant, routed VNI", Import: t(50001), Export: t(50001)},
		{Name: "BLUE-WEB", Customer: "Umbrella", Description: "Web segment, VNI 10010", Import: t(10010), Export: t(10010)},
		{Name: "BLUE-DB", Customer: "Umbrella", Description: "Database segment, VNI 10020", Import: t(10020), Export: t(10020)},
	}
}

const blueMAC = "00:50:56:10:00:01"

// NewServices builds the service routes.
func NewServices() *Services {
	s := &Services{named: map[string]int{}}
	pe := func(i int) netip.Addr { return sites[i].id }
	rd := func(a netip.Addr, n uint16) bgp.RouteDistinguisherInterface {
		return must(bgp.NewRouteDistinguisherIPAddressAS(a, n))
	}
	vpn := func(site int, vrf uint16, label uint32, prefix string, path []uint32, rts ...uint32) {
		f := bgp.RF_IPv4_VPN
		p := netip.MustParsePrefix(prefix)
		nh := pe(site)
		if p.Addr().Is6() {
			f, nh = bgp.RF_IPv6_VPN, netip.AddrFrom16(pe(site).As16())
		}
		a := &Attrs{NextHop: nh, Path: path, LocalPref: 100, Originator: pe(site)}
		for _, n := range rts {
			a.Ext = append(a.Ext, rt(n))
		}
		s.add(fmt.Sprintf("%s@%d", prefix, site), Route{f, must(bgp.NewLabeledVPNIPAddrPrefix(p, *bgp.NewMPLSLabelStack(label), rd(pe(site), vrf))), a})
	}
	for i := range 12 { // Acme: dual-homed hub and many branches.
		vpn(i%6, 102, uint32(24100+i), fmt.Sprintf("10.10.%d.0/24", i+1), []uint32{65010}, 1002)
		vpn(i%4, 200, uint32(24200+i), fmt.Sprintf("10.20.%d.0/24", i+1), []uint32{65020}, 2001)
		vpn(i%3, 300, uint32(24300+i), fmt.Sprintf("10.30.%d.0/24", i+1), nil, 3001)
	}
	vpn(0, 101, 24001, "10.10.0.0/16", []uint32{65010}, 1001)
	vpn(1, 101, 24002, "10.10.0.0/16", []uint32{65010}, 1001)
	vpn(0, 101, 24001, "0.0.0.0/0", nil, 1001)
	vpn(1, 200, 24003, "2001:db8:2000::/48", []uint32{65020}, 2001)
	vpn(1, 900, 24900, "10.90.0.0/24", nil, 9000)
	vpn(2, 900, 24901, "10.90.0.0/24", nil, 9000)
	vpn(3, 777, 24777, "10.77.0.0/24", nil, 7777) // Nobody documented this one.

	vxlan := bgp.NewEncapExtended(bgp.TUNNEL_TYPE_VXLAN)
	leaf := func(i int) netip.Addr { return netip.AddrFrom4([4]byte{10, 255, 1, byte(i)}) } //nolint:gosec // small
	for l := 1; l <= 4; l++ {
		for n, vni := range []uint32{10010, 10020} {
			a := &Attrs{NextHop: leaf(l), LocalPref: 100, Originator: leaf(l), Ext: []bgp.ExtendedCommunityInterface{rt(vni), vxlan},
				PMSI: bgp.NewPathAttributePmsiTunnel(bgp.PMSI_TUNNEL_TYPE_INGRESS_REPL, false, vni, must(bgp.NewIngressReplTunnelID(leaf(l))))}
			s.add("", Route{bgp.RF_EVPN, must(bgp.NewEVPNMulticastEthernetTagRoute(rd(leaf(l), uint16(vni)), 0, leaf(l))), a}) //nolint:gosec // both fit
			for h := range 6 {
				host := netip.AddrFrom4([4]byte{10, 50, byte(10 * (n + 1)), byte(10*l + h)})
				mac := fmt.Sprintf("00:50:56:%02d:%02d:%02d", 10*(n+1), l, h+1)
				s.add("", s.host(leaf(l), vni, mac, host, 0))
			}
		}
		a := &Attrs{NextHop: leaf(l), LocalPref: 100, Originator: leaf(l), Ext: []bgp.ExtendedCommunityInterface{rt(50001), vxlan, routerMAC(l)}}
		for n := range 16 { // Networks behind each leaf.
			s.add("", prefixRoute(rd(leaf(l), 501), netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 60, byte(16*(l-1) + n), 0}), 24), 50001, a)) //nolint:gosec // small
		}
		s.add("", prefixRoute(rd(leaf(l), 501), netip.MustParsePrefix(fmt.Sprintf("2001:db8:60:%d::/64", l)), 50001, a))
		if l <= 2 { // The border leaves lead out of the data center.
			s.add("", prefixRoute(rd(leaf(l), 501), netip.MustParsePrefix("0.0.0.0/0"), 50001, a))
		}
	}
	// One server multihomed to leaf 1 and 2.
	esi := bgp.EthernetSegmentIdentifier{Type: bgp.ESI_ARBITRARY, Value: []byte{0, 0, 0, 0, 0, 0, 0, 1, 2}}
	for l := 1; l <= 2; l++ {
		s.add("", Route{bgp.RF_EVPN, must(bgp.NewEVPNEthernetSegmentRoute(rd(leaf(l), 1), esi, leaf(l))), &Attrs{NextHop: leaf(l), LocalPref: 100, Originator: leaf(l),
			Ext: []bgp.ExtendedCommunityInterface{&bgp.ESImportRouteTarget{ESImport: net.HardwareAddr{0, 0, 0, 0, 0, 1}}}}})
		s.add("", Route{bgp.RF_EVPN, bgp.NewEVPNEthernetAutoDiscoveryRoute(rd(leaf(l), 10010), esi, 0, 10010), &Attrs{NextHop: leaf(l), LocalPref: 100, Originator: leaf(l),
			Ext: []bgp.ExtendedCommunityInterface{rt(10010), vxlan, bgp.NewESILabelExtended(0, false)}}})
	}
	s.add("mover@1", s.host(leaf(1), 10010, blueMAC, ip("10.50.10.200"), 0))
	s.add("mover@3", Route{bgp.RF_EVPN, s.host(leaf(3), 10010, blueMAC, ip("10.50.10.200"), 0).NLRI, nil})
	return s
}

// prefixRoute is an EVPN route of type 5, which carries an IP prefix.
func prefixRoute(rd bgp.RouteDistinguisherInterface, p netip.Prefix, vni uint32, a *Attrs) Route {
	gw := netip.IPv4Unspecified()
	if p.Addr().Is6() {
		gw = netip.IPv6Unspecified()
	}
	none := bgp.EthernetSegmentIdentifier{Type: bgp.ESI_ARBITRARY, Value: make([]byte, 9)}
	return Route{bgp.RF_EVPN, must(bgp.NewEVPNIPPrefixRoute(rd, none, 0, uint8(p.Bits()), p.Addr(), gw, vni)), a} //nolint:gosec // at most 128
}

func routerMAC(l int) *bgp.RouterMacExtended {
	return &bgp.RouterMacExtended{Mac: net.HardwareAddr{0x52, 0x54, 0, 0, 0, byte(l)}} //nolint:gosec // small
}

func (s *Services) host(leaf netip.Addr, vni uint32, mac string, addr netip.Addr, moves uint32) Route {
	l := int(leaf.As4()[3])
	a := &Attrs{NextHop: leaf, LocalPref: 100, Originator: leaf,
		Ext: []bgp.ExtendedCommunityInterface{rt(vni), rt(50001), bgp.NewEncapExtended(bgp.TUNNEL_TYPE_VXLAN), routerMAC(l)}}
	if moves > 0 {
		a.Ext = append(a.Ext, bgp.NewMacMobilityExtended(moves, false))
	}
	none := bgp.EthernetSegmentIdentifier{Type: bgp.ESI_ARBITRARY, Value: make([]byte, 9)}
	rd := must(bgp.NewRouteDistinguisherIPAddressAS(leaf, uint16(vni))) //nolint:gosec // VNIs here fit
	return Route{bgp.RF_EVPN, must(bgp.NewEVPNMacIPAdvertisementRoute(rd, none, 0, mac, addr, []uint32{vni, 50001})), a}
}

func (s *Services) add(name string, r Route) {
	if name != "" {
		s.named[name] = len(s.routes)
	}
	s.routes = append(s.routes, r)
}

// set replaces the attributes of a named route and returns its key.
func (s *Services) set(name string, a *Attrs) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.named[name]
	s.routes[k].Attrs = a
	return k
}

func (s *Services) attrs(name string) Attrs {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return *s.routes[s.named[name]].Attrs
}

// Keys implements Table.
func (s *Services) Keys() iter.Seq[int] {
	return func(yield func(int) bool) {
		for i := range s.routes {
			if !yield(i) {
				return
			}
		}
	}
}

// Get implements Table.
func (s *Services) Get(key int) []Route {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return []Route{s.routes[key]}
}

// only limits services to some families.
type only struct {
	*Services
	families []bgp.Family
}

// Get implements Table.
func (o only) Get(key int) []Route {
	rs := o.Services.Get(key)
	for _, f := range o.families {
		if rs[0].Family == f {
			return rs
		}
	}
	return nil
}
