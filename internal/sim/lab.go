package sim

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jvoss/bgpexplorer/internal/collector"
	"github.com/jvoss/bgpexplorer/internal/pki"
)

// Lab describes the files of a development environment.
type Lab struct {
	Dir    string
	Server string // Host and port where collectors reach the server.
}

// siteNames spells out the city codes that router names start with.
var siteNames = map[string]string{
	"ams": "Amsterdam", "fra": "Frankfurt", "lon": "London", "nyc": "New York", "par": "Paris", "mad": "Madrid", "mil": "Milan", "zrh": "Zurich",
	"vie": "Vienna", "waw": "Warsaw", "prg": "Prague", "sto": "Stockholm", "cph": "Copenhagen", "dub": "Dublin", "bru": "Brussels", "ber": "Berlin",
	"ham": "Hamburg", "muc": "Munich", "ash": "Ashburn", "chi": "Chicago", "dal": "Dallas", "mia": "Miami", "lax": "Los Angeles", "sea": "Seattle",
	"rr1": "Route reflectors",
}

// Neighbors is what the lab sets up on the server, as an operator would: the
// fleet connects from two ranges, brings its own names, and the city follows
// from the address.
func Neighbors() (neighbors, locations map[string]any) {
	places := make([]any, 0, len(cities))
	for i, x := range cities {
		places = append(places, map[string]any{"name": siteNames[x.code], "ranges": []string{fmt.Sprintf("127.0.%d.0/24", 16+i)}})
	}
	return map[string]any{"neighbors": []any{
		map[string]any{"name": "Access routers", "description": "Any provider edge router", "address": "127.0.16.0/20", "asn": ASN, "collectors": []string{"edge-1"}},
		map[string]any{"name": "Access routers, second range", "address": "127.0.32.0/20", "asn": ASN, "collectors": []string{"edge-1"}},
	}}, map[string]any{"locations": places}
}

// PublicASNames is a short extract of the public list, in the format that
// RIPE NCC publishes.
const PublicASNames = `174 COGENT-174, US
1299 TWELVE99 Arelion, fka Telia Carrier, SE
2914 NTT-DATA-2914, US
3356 LEVEL3, US
13335 CLOUDFLARENET, US
15169 GOOGLE, US
`

// Communities explain what the simulated routing policy sets, and some of the
// largest networks publish.
func Communities() (own map[string]any, public string) {
	ours := []any{
		map[string]any{"pattern": fmt.Sprintf("%d:100", ASN), "text": "Learned from transit"},
		map[string]any{"pattern": fmt.Sprintf("%d:200", ASN), "text": "Learned from a peer"},
		map[string]any{"pattern": fmt.Sprintf("%d:100x", ASN), "text": "Came in at edge router $0"},
		map[string]any{"pattern": fmt.Sprintf("%d:1:nnn", ASN), "text": "Came in at location $0"},
	}
	return map[string]any{"communities": ours}, `174:21000,Learned in North America from a peer
174:21001,Learned in North America from a customer
174:22013,Learned in Europe from a customer
1299:20000,Learned in Europe
2914:420,Peer route
3356:3,North America
`
}

// ASNames are the names an operator would add.
func ASNames() map[string]any {
	return map[string]any{"names": []any{
		map[string]any{"first": ASN, "name": "Lab backbone", "description": "Our own network", "ours": true},
		map[string]any{"first": 65000, "last": 65099, "name": "Customer sites", "description": "Private numbers for customer edge routers"},
		map[string]any{"first": 65010, "name": "Acme headquarters"},
		map[string]any{"first": 3356, "name": "Lumen", "description": "Transit in Frankfurt"},
	}}
}

func siteName(router string) string {
	code, _, _ := strings.Cut(router, "-")
	return siteNames[code]
}

// Write creates certificates and the configuration of two collectors. The
// first takes every router, the second only the redundant sessions. An
// existing certificate authority is kept, so that Write can run again.
func (l Lab) Write() error {
	if err := os.WriteFile(filepath.Join(l.Dir, "unassigned.txt"), []byte(Unassigned), 0o600); err != nil {
		return fmt.Errorf("write unassigned space: %w", err)
	}
	keys := filepath.Join(l.Dir, "pki")
	if _, err := os.Stat(filepath.Join(keys, "ca.crt")); err != nil {
		if err := pki.InitCA(keys); err != nil {
			return fmt.Errorf("create certificate authority: %w", err)
		}
	}
	host, _, _ := strings.Cut(l.Server, ":")
	for name, hosts := range map[string][]string{"server": {host}, "edge-1": nil, "edge-2": nil} {
		if err := pki.Issue(keys, name, hosts); err != nil {
			return fmt.Errorf("issue certificate: %w", err)
		}
	}
	for i, city := range []string{"Amsterdam", "Frankfurt"} {
		if err := l.collector(i, city, keys); err != nil {
			return err
		}
	}
	return nil
}

func (l Lab) collector(i int, city, keys string) error {
	id := fmt.Sprintf("edge-%d", i+1)
	c := collector.Config{ID: id, Location: city}
	c.Server.Address, c.Server.CA = l.Server, filepath.Join(keys, "ca.crt")
	c.Server.Cert, c.Server.Key = filepath.Join(keys, id+".crt"), filepath.Join(keys, id+".key")
	c.Spool.Dir, c.Spool.MaxBytes = filepath.Join(l.Dir, "spool-"+id), 1<<30
	c.Metrics.Listen = fmt.Sprintf("0.0.0.0:%d", 9101+i)
	c.BGP.ASN, c.BGP.RouterID = ASN, fmt.Sprintf("10.255.0.%d", 251+i)
	c.BGP.Listen = []string{fmt.Sprintf("0.0.0.0:%d", []int{179, 1179}[i])}
	add := func(name string, src netip.Addr, more ...string) {
		c.BGP.Neighbors = append(c.BGP.Neighbors, collector.Neighbor{Name: name, Location: siteName(name), Address: src.String(), ASN: ASN, Addresses: more})
	}
	for n, s := range sites {
		src := netip.AddrFrom4([4]byte{127, 0, 1, byte(n + 1)})
		add(s.name, src, fmt.Sprintf("2001:db8:ffff::aff:%d", n+1))
		if i == 0 && n < 2 {
			c.BMP.Routers = append(c.BMP.Routers, collector.BMPRouter{Name: s.name, Location: siteName(s.name), Address: src.String()})
		}
	}
	add("rr1", ip("127.0.1.10"))
	if i == 0 {
		c.BMP.Listen = "0.0.0.0:11019"
	}
	b, err := yaml.Marshal(&c)
	if err != nil {
		return fmt.Errorf("encode collector configuration: %w", err)
	}
	if err := os.WriteFile(filepath.Join(l.Dir, id+".yaml"), b, 0o600); err != nil {
		return fmt.Errorf("write collector configuration: %w", err)
	}
	return nil
}
