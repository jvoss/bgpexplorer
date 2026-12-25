package sim

import (
	"fmt"
	"net/netip"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"

	"github.com/jvoss/bgpexplorer/internal/metastore"
)

type city struct {
	code string
	x, y float64
}

var cities = []city{
	{"ams", 4.9, 52.4}, {"fra", 8.7, 50.1}, {"lon", -0.1, 51.5}, {"nyc", -74, 40.7}, {"par", 2.3, 48.9}, {"mad", -3.7, 40.4},
	{"mil", 9.2, 45.5}, {"zrh", 8.5, 47.4}, {"vie", 16.4, 48.2}, {"waw", 21, 52.2}, {"prg", 14.4, 50.1}, {"sto", 18.1, 59.3},
	{"cph", 12.6, 55.7}, {"dub", -6.3, 53.3}, {"bru", 4.4, 50.8}, {"ber", 13.4, 52.5}, {"ham", 10, 53.6}, {"muc", 11.6, 48.1},
	{"ash", -77.5, 39}, {"chi", -87.6, 41.9}, {"dal", -96.8, 32.8}, {"mia", -80.2, 25.8}, {"lax", -118.2, 34.1}, {"sea", -122.3, 47.6},
}

// FleetRouter names the i-th extra router and gives its loopback.
func FleetRouter(i int) (name string, id netip.Addr) {
	c := cities[i%len(cities)]
	return fmt.Sprintf("%s-pe%d", c.code, i/len(cities)+1), netip.AddrFrom4([4]byte{10, 255, byte(16 + i>>8&15), byte(i & 255)})
}

// FleetSource is the address the i-th extra router connects from. Every city
// has a range of its own, 127.0.16.0/24 upward.
func FleetSource(i int) netip.Addr {
	return netip.AddrFrom4([4]byte{127, 0, byte(16 + i%len(cities)), byte(i/len(cities) + 1)}) //nolint:gosec // a few thousand at most
}

// fleet adds many routers that take their routes from the sites, which is how
// a provider's access layer looks from a collector.
func (n *Network) fleet() {
	for i := range n.cfg.Fleet {
		name, id := FleetRouter(i)
		c := cities[i%len(cities)]
		if i%41 == 40 { // A few have a metric that somebody forgot to restore.
			c = cities[3]
			if i%2 == 0 {
				c = cities[2]
			}
		}
		r := &Router{Name: name, Source: FleetSource(i), ID: id, ASN: ASN, Families: []bgp.Family{bgp.RF_IPv4_UC, bgp.RF_IPv6_UC},
			Table: n.Internet.SelectedFrom(c.x, c.y), Log: n.cfg.Log}
		n.addView(r)
	}
}

var (
	customers  = []string{"Northwind", "Contoso", "Fabrikam", "Tailspin", "Wingtip", "Litware", "Proseware", "Adventure", "Woodgrove", "Lucerne", "Graphic", "Trey", "Alpine", "Coho", "Humongous", "Margie"}
	businesses = []string{"Bank", "Retail", "Logistics", "Health", "Energy", "Media", "Foods", "Air"}
	purposes   = []string{"CORP", "VOICE", "GUEST", "PAY", "OT"}
)

// Customers is a catalog of n more VPNs, each any-to-any.
func Customers(n int) []metastore.VRF {
	out := make([]metastore.VRF, n)
	for i := range out {
		who := customers[i/len(purposes)%len(customers)] + " " + businesses[i/len(purposes)/len(customers)%len(businesses)]
		t := []string{fmt.Sprintf("%d:%d", ASN, 100000+i)}
		out[i] = metastore.VRF{Name: fmt.Sprintf("C%05d-%s", 10000+i/len(purposes), purposes[i%len(purposes)]), Customer: who, Description: "Any-to-any VPN", Import: t, Export: t}
	}
	return out
}

// customerRoutes gives each customer VPN between two and nine sites. Half of
// them use EVPN prefix routes, the others VPNv4.
func (s *Services) customerRoutes(vpns, routers int) {
	if routers == 0 {
		return
	}
	for i := range vpns {
		h := int(hash("vpn", i) % 1000)
		for site := range 2 + h%8 {
			_, pe := FleetRouter((h*7 + site*13) % routers)
			p := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(site), byte(i), 0}), 24)
			label := uint32(100000 + i)
			rd := must(bgp.NewRouteDistinguisherIPAddressAS(pe, uint16(1000+i)))
			a := &Attrs{NextHop: pe, LocalPref: 100, Originator: pe, Ext: []bgp.ExtendedCommunityInterface{rt(label)}}
			if i%2 == 0 {
				a.Ext = append(a.Ext, bgp.NewEncapExtended(bgp.TUNNEL_TYPE_VXLAN), routerMAC(site+1))
				s.add("", prefixRoute(rd, p, label, a))
				continue
			}
			s.add("", Route{bgp.RF_IPv4_VPN, must(bgp.NewLabeledVPNIPAddrPrefix(p, *bgp.NewMPLSLabelStack(label), rd)), a})
		}
	}
}
