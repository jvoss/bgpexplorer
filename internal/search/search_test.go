package search_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
)

var lite = []routestore.Table{{Router: "r1", RD: "0:5"}}

var errBroken = errors.New("database is down")

func vrfs(name string) (routestore.VRF, error) {
	switch name {
	case "RED":
		return routestore.VRF{Targets: []string{"65000:1", "65000:2"}}, nil
	case "LITE":
		return routestore.VRF{Tables: lite}, nil
	case "EMPTY":
		return routestore.VRF{}, nil
	case "BROKEN":
		return routestore.VRF{}, errBroken
	}
	return routestore.VRF{}, search.ErrUnknownVRF
}

var names = search.Lookup{VRF: vrfs, Location: func(name string) ([]string, error) {
	switch name {
	case "New York":
		return []string{"10.0.0.1", "10.0.0.2"}, nil
	case "BROKEN":
		return nil, errBroken
	}
	return nil, search.ErrUnknownLocation
}}

func p[T any](v T) *T { return &v }

func TestParse(t *testing.T) {
	pfx := netip.MustParsePrefix
	for q, want := range map[string]routestore.Filter{
		"":                                     {},
		`location:"New York" AS5`:              {Routers: []string{"10.0.0.1", "10.0.0.2"}, ASNs: []uint32{5}},
		"192.0.2.1":                            {Prefix: pfx("192.0.2.1/32"), Match: routestore.MatchLongest},
		"2001:db8::1":                          {Prefix: pfx("2001:db8::1/128"), Match: routestore.MatchLongest},
		"192.0.2.7/24":                         {Prefix: pfx("192.0.2.0/24"), Match: routestore.MatchExact},
		"within:10.0.0.0/8 AS65000 as:1.1":     {Prefix: pfx("10.0.0.0/8"), Match: routestore.MatchLonger, ASNs: []uint32{65000, 65537}},
		"covering:2001:db8::/48":               {Prefix: pfx("2001:db8::/48"), Match: routestore.MatchCovers},
		"origin:AS65001":                       {OriginAS: p(uint32(65001))},
		"vpnv4 family:vpnv6":                   {Families: []string{"vpnv4", "vpnv6"}},
		"RT:target:65000:100 rd:10.0.0.1:5":    {RouteTargets: []string{"65000:100"}, AnyRD: "10.0.0.1:5"},
		"vrf:RED rt:65000:7 rt:65000:8":        {RouteTargets: []string{"65000:1", "65000:2"}, MoreTargets: [][]string{{"65000:7"}, {"65000:8"}}},
		"router:pe1 peer:192.0.2.1 router:pe1": {Router: "pe1", Peer: "192.0.2.1"},
		"vrf:LITE 1.1.1.1":                     {VRFs: []routestore.VRF{{Tables: lite}}, Prefix: pfx("1.1.1.1/32"), Match: routestore.MatchLongest},
		"vrf:RED":                              {RouteTargets: []string{"65000:1", "65000:2"}},
		"00-50-56-AA-BB-CC type:2":             {MAC: "00:50:56:aa:bb:cc", EVPNType: 2},
		"00:11:22:33:44:55:66:77:88:AA":        {ESI: "00:11:22:33:44:55:66:77:88:aa"},
		"65000:100 65000:1:2":                  {Communities: []string{"65000:100", "65000:1:2"}},
		"community:no-export":                  {Communities: []string{"no-export"}},
		`path:"^65001 .* 65002$"  peer:rr1`:    {ASPath: "^65001 .* 65002$", Peer: "rr1"},
		"vni:10010 nh:2001:DB8::1":             {Label: p(uint32(10010)), NextHop: "2001:db8::1"},
		"collector:c1 rib:loc-rib nlri:x":      {Collector: "c1", RIB: "loc-rib", NLRI: "x"},
	} {
		got, err := search.Parse(q, names)
		require.NoError(t, err, q)
		assert.Equal(t, want, *got, q)
	}
}

func TestParseErrors(t *testing.T) {
	for q, want := range map[string]string{
		"hello": "not recognized", "rt:x": "route target", "rd:x": "route distinguisher", "origin:x": "AS number", "as:x": "AS number",
		"prefix:x": "IP address or prefix", "10.0.0.0/8 11.0.0.0/8": "one address", "path:(": "regular expression", `path:"x`: "not closed",
		"label:x": "label", "type:0": "route type", "mac:x": "MAC", "esi:x": "Ethernet segment", "nh:x": "IP address", "family:x": "Known families",
		"origin:1 origin:2": "only once", "00:50:56:00:00:01 mac:00:50:56:00:00:02": "only once", "encap:vxlan encap:mpls": "only once", "vrf:NOPE": "no VRF named", "vrf:EMPTY": "no import", "rt:": "needs a value",
		strings.Repeat("a", 1001): "longer than", strings.Repeat("AS1 ", 21): "more than",
	} {
		_, err := search.Parse(q, names)
		var e *search.Error
		require.ErrorAs(t, err, &e, q)
		assert.Contains(t, e.Error(), want, q)
	}
	_, err := search.Parse("vrf:BROKEN", names)
	assert.ErrorIs(t, err, errBroken)
}

func FuzzParse(f *testing.F) {
	f.Add(`path:"^65001" vrf:RED 10.0.0.0/8`)
	f.Fuzz(func(_ *testing.T, q string) { _, _ = search.Parse(q, names) })
}

func TestTables(t *testing.T) {
	r, err := search.Parse("router:pe1", search.Lookup{})
	require.NoError(t, err)
	assert.Equal(t, "pe1", r.Router)
	f, err := search.Parse("table:vpn 10.0.0.1", search.Lookup{})
	require.NoError(t, err)
	assert.Equal(t, []string{"vpnv4", "vpnv6", "l2vpn-evpn"}, f.Families)
	f, err = search.Parse("family:vpnv6 table:VPN family:ipv4-unicast", search.Lookup{})
	require.NoError(t, err)
	assert.Equal(t, []string{"vpnv6"}, f.Families)
	f, err = search.Parse("table:global", search.Lookup{})
	require.NoError(t, err)
	assert.True(t, f.Global)
	// Routers can report VRFs in the families of the global table.
	some := search.Lookup{Reported: func() (bool, error) { return true, nil }}
	f, err = search.Parse("table:vpn", some)
	require.NoError(t, err)
	assert.Equal(t, routestore.Filter{InVRF: true}, *f)
	f, err = search.Parse("table:vpn family:ipv4-unicast", some)
	require.NoError(t, err)
	assert.Equal(t, routestore.Filter{InVRF: true, Families: []string{"ipv4-unicast"}}, *f)
	_, err = search.Parse("table:vpn", search.Lookup{Reported: func() (bool, error) { return false, errBroken }})
	require.ErrorIs(t, err, errBroken)
	_, err = search.Parse("family:vpnv6 table:global", search.Lookup{})
	require.ErrorContains(t, err, "does not hold")
	_, err = search.Parse("table:x", search.Lookup{})
	assert.ErrorContains(t, err, "not a table")
}

func TestLocations(t *testing.T) {
	_, err := search.Parse("location:Atlantis", names)
	require.ErrorContains(t, err, `No router is at a location named "Atlantis"`)
	_, err = search.Parse("location:BROKEN", names)
	assert.ErrorIs(t, err, errBroken)
}

func TestAttributeTerms(t *testing.T) {
	f, err := search.Parse("attr:med attr:otc attr:99=0xDEad med:>=100 pathlen:<4 localpref:200 encap:VXLAN aggregator:AS1", search.Lookup{})
	require.NoError(t, err)
	assert.Equal(t, []string{"med"}, f.Present)
	assert.Equal(t, []routestore.RawAttribute{{Type: 35}, {Type: 99, Hex: "dead"}}, f.Raw)
	assert.Equal(t, []routestore.Comparison{{Column: "med", Op: ">=", Value: 100}, {Column: "pathlen", Op: "<", Value: 4}, {Column: "localpref", Op: "=", Value: 200}}, f.Numbers)
	assert.Equal(t, map[string]string{"encap": "vxlan", "aggregator": "as1"}, f.Texts)
	for _, q := range []string{"attr:nonsense", "attr:300", "attr:35=zz", "med:x", "med:=<3", "med:-1"} {
		_, err := search.Parse(q, search.Lookup{})
		require.Error(t, err, q)
	}
}
