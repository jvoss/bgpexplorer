package bgpdecode

import (
	"testing"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
)

func TestOtherAttributes(t *testing.T) {
	stored := formatOther(bgp.NewPathAttributeUnknown(bgp.BGP_ATTR_FLAG_OPTIONAL|bgp.BGP_ATTR_FLAG_TRANSITIVE|bgp.BGP_ATTR_FLAG_PARTIAL, 35, []byte{0, 0, 0xfd, 0xe8}))
	assert.Equal(t, "type 35 [e0]: 0x0000fde8", stored)
	assert.Equal(t, OtherAttribute{Type: 35, Name: "Only to customer", Flags: []string{"optional", "transitive", "partial"},
		Value: "AS65000 marked the route as for its customers only", Raw: "0000fde8"}, Describe(stored))
	tunnel := bgp.NewPathAttributeTunnelEncap([]*bgp.TunnelEncapTLV{bgp.NewTunnelEncapTLV(bgp.TUNNEL_TYPE_VXLAN, []bgp.TunnelEncapSubTLVInterface{bgp.NewTunnelEncapSubTLVColor(7)})})
	assert.Contains(t, Describe(formatOther(tunnel)).Value, "7")
	for stored, want := range map[string]string{
		"type 21 [80]: 0x050000fde8": "at most 5, set by AS65000",
		"type 25 [c0]: 0x000220010db800000000000000000000000100640002" + "20010db800000000000000000000000100": "",
		"type 25 [c0]: 0x000220010db80000000000000000000000010064":                                            "rt:[2001:db8::1]:100",
		"type 36 [c0]: 0x020000fde80001460000fde9000280":                                                      "65000:1 (EVPN), 65001:2 (IP VPN)",
		"type 36 [c0]: 0x0200":                                    "",
		"type 38 [c0]: 0x0100000007":                              "mode 1, discriminator 7",
		"type 128 [c0]: 0x0000fde8400101004005040000006480ee0100": "from AS65000, Origin, Local preference 100, type 238",
		"type 128 [c0]: 0x0000fde8400109":                         "",
		"type 23 [c0]: 0x0008ffff":                                "",
		"type 99 [c0]: 0x01":                                      "",
	} {
		d := Describe(stored)
		assert.Equal(t, want, d.Value, stored)
		assert.NotEmpty(t, d.Raw)
	}
	assert.Equal(t, "something else", Describe("something else").Raw)
}

func FuzzDescribe(f *testing.F) {
	f.Add(uint8(23), []byte{0, 8, 0, 2, 4, 0})
	f.Add(uint8(128), []byte{0, 0, 0, 1, 0x50, 1, 0})
	f.Fuzz(func(_ *testing.T, typ uint8, b []byte) {
		Describe(formatOther(bgp.NewPathAttributeUnknown(bgp.BGP_ATTR_FLAG_OPTIONAL, bgp.BGPAttrType(typ), b)))
	})
}
