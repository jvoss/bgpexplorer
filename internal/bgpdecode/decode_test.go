package bgpdecode_test

import (
	"net/netip"
	"testing"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

// parse sends a message through its wire encoding.
func parse(t testing.TB, m *bgp.BGPMessage, opts ...*bgp.MarshallingOption) *bgpdecode.Update {
	t.Helper()
	b, err := m.Serialize(opts...)
	require.NoError(t, err)
	h := &bgp.BGPHeader{}
	require.NoError(t, h.DecodeFromBytes(b))
	opt := &bgp.MarshallingOption{}
	if len(opts) > 0 {
		opt = opts[0]
	}
	u, err := bgpdecode.Parse(h, b[bgp.BGP_HEADER_LENGTH:], opt)
	require.NoError(t, err)
	return u
}

func TestEveryRouteTypeAnnounceAndWithdraw(t *testing.T) {
	for _, c := range testbgp.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			name, ok := bgpdecode.FamilyName(c.Family)
			require.True(t, ok)
			nlris := []bgp.PathNLRI{{NLRI: c.NLRI}}
			attrs := append(testbgp.Path(65001, 65002), c.Attrs...)
			attrs = append(attrs, testbgp.Must(bgp.NewPathAttributeMpReachNLRI(c.Family, nlris, netip.MustParseAddr(c.NextHop))))
			u := parse(t, bgp.NewBGPUpdateMessage(nil, attrs, nil))
			require.Len(t, u.Routes, 1)
			r := u.Routes[0]
			assert.Equal(t, name, r.GetFamily())
			assert.Equal(t, c.WantNLRI, r.GetNlri())
			assert.Equal(t, c.WantRD, r.GetRd())
			assert.Equal(t, c.WantLabels, r.GetLabels())
			assert.False(t, r.GetWithdrawn())
			assert.Equal(t, c.NextHop, u.Attributes.GetNextHop())
			assert.Equal(t, "65001 65002", u.Attributes.GetAsPath())

			// A withdrawal must produce the same key, or the route never leaves.
			w := parse(t, bgp.NewBGPUpdateMessage(nil, []bgp.PathAttributeInterface{
				testbgp.Must(bgp.NewPathAttributeMpUnreachNLRI(c.Family, nlris))}, nil))
			require.Len(t, w.Routes, 1)
			assert.True(t, w.Routes[0].GetWithdrawn())
			assert.Equal(t, r.GetNlri(), w.Routes[0].GetNlri())
			assert.Equal(t, r.GetRd(), w.Routes[0].GetRd())
			assert.Nil(t, w.Attributes)
		})
	}
}

func TestAllAttributes(t *testing.T) {
	ip := netip.MustParseAddr
	attrs := []bgp.PathAttributeInterface{
		bgp.NewPathAttributeOrigin(bgp.BGP_ORIGIN_ATTR_TYPE_INCOMPLETE),
		bgp.NewPathAttributeAsPath([]bgp.AsPathParamInterface{
			bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_CONFED_SEQ, []uint32{64512, 64513}),
			bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_CONFED_SET, []uint32{64514}),
			bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_SEQ, []uint32{65001, 4200000000}),
			bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_SET, []uint32{65003, 65004}),
		}),
		testbgp.Must(bgp.NewPathAttributeNextHop(ip("192.0.2.1"))),
		bgp.NewPathAttributeMultiExitDisc(0),
		bgp.NewPathAttributeLocalPref(200),
		bgp.NewPathAttributeAtomicAggregate(),
		testbgp.Must(bgp.NewPathAttributeAggregator(uint32(65010), ip("192.0.2.9"))),
		bgp.NewPathAttributeCommunities([]uint32{65000<<16 | 666, 0xFFFFFF01, 0xFFFF029A}),
		testbgp.Must(bgp.NewPathAttributeOriginatorId(ip("10.0.0.1"))),
		testbgp.Must(bgp.NewPathAttributeClusterList([]netip.Addr{ip("10.0.0.2"), ip("10.0.0.3")})),
		testbgp.ExtComms(
			testbgp.RT(65000, 1),
			bgp.NewFourOctetAsSpecificExtended(bgp.EC_SUBTYPE_ROUTE_TARGET, 4200000000, 7, true),
			bgp.NewFourOctetAsSpecificExtended(bgp.EC_SUBTYPE_ROUTE_TARGET, 65000, 1, true),
			testbgp.Must(bgp.NewIPv4AddressSpecificExtended(bgp.EC_SUBTYPE_ROUTE_TARGET, ip("10.9.9.9"), 5, true)),
			bgp.NewTwoOctetAsSpecificExtended(bgp.EC_SUBTYPE_ROUTE_ORIGIN, 65000, 9, true),
			bgp.NewTwoOctetAsSpecificExtended(0x08, 65000, 9, true),
			bgp.NewColorExtended(100),
			bgp.NewESILabelExtended(55, true),
			bgp.NewMacMobilityExtended(7, true),
			bgp.NewDefaultGatewayExtended(),
			&bgp.UnknownExtended{Type: 0x88, Value: []byte{1, 2, 3, 4, 5, 6, 7}},
		),
		bgp.NewPathAttributeAigp([]bgp.AigpTLVInterface{bgp.NewAigpTLVIgpMetric(1234)}),
		bgp.NewPathAttributeLargeCommunities([]*bgp.LargeCommunity{bgp.NewLargeCommunity(4200000000, 1, 2)}),
		bgp.NewPathAttributeUnknown(bgp.BGP_ATTR_FLAG_OPTIONAL|bgp.BGP_ATTR_FLAG_TRANSITIVE, 99, []byte{0xde, 0xad}),
	}
	n := testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix("198.51.100.0/24")))
	u := parse(t, bgp.NewBGPUpdateMessage(nil, attrs, []bgp.PathNLRI{{NLRI: n}}))
	a := u.Attributes

	assert.Equal(t, "incomplete", a.GetOrigin())
	assert.Equal(t, "(64512 64513) [64514] 65001 4200000000 {65003,65004}", a.GetAsPath())
	assert.Equal(t, uint32(3), a.GetAsPathLength(), "a set counts once and confederations not at all")
	assert.Zero(t, a.GetOriginAs(), "an AS_SET has no single origin")
	assert.Equal(t, "192.0.2.1", a.GetNextHop())
	require.NotNil(t, a.Med, "MED 0 is different from no MED")
	assert.Equal(t, uint32(200), a.GetLocalPref())
	assert.True(t, a.GetAtomicAggregate())
	assert.Equal(t, "65010 192.0.2.9", a.GetAggregator())
	assert.Equal(t, []string{"65000:666", "no-export", "blackhole"}, a.GetCommunities())
	assert.Equal(t, []string{"4200000000:1:2"}, a.GetLargeCommunities())
	assert.Equal(t, []string{"65000:1", "4200000000:7", "65000L:1", "10.9.9.9:5"}, a.GetRouteTargets())
	assert.Subset(t, a.GetExtCommunities(), []string{"rt:65000:1", "soo:65000:9", "0x08:65000:9", "color:100",
		"esi-label:55:single-active", "mac-mobility:7:sticky", "default-gateway", "unknown:0x8801020304050607"})
	assert.Equal(t, "10.0.0.1", a.GetOriginatorId())
	assert.Equal(t, []string{"10.0.0.2", "10.0.0.3"}, a.GetClusterList())
	assert.Equal(t, uint64(1234), a.GetAigp())
	assert.True(t, a.GetMacSticky())
	assert.Equal(t, []string{"type 99 [c0]: 0xdead"}, a.GetOther())
	assert.NotZero(t, a.GetHash())
}

func TestEVPNFields(t *testing.T) {
	for _, c := range testbgp.Cases() {
		if c.Name != "evpn type 2 mac and ipv4, symmetric irb" && c.Name != "evpn type 3 inclusive multicast" &&
			c.Name != "evpn type 5 ipv6 prefix with gateway" {
			continue
		}
		attrs := append(testbgp.Path(), c.Attrs...)
		attrs = append(attrs, testbgp.Must(bgp.NewPathAttributeMpReachNLRI(c.Family, []bgp.PathNLRI{{NLRI: c.NLRI}}, netip.MustParseAddr(c.NextHop))))
		u := parse(t, bgp.NewBGPUpdateMessage(nil, attrs, nil))
		e, a := u.Routes[0].GetEvpn(), u.Attributes
		assert.Equal(t, "vxlan", a.GetEncapsulation())
		switch e.GetRouteType() {
		case 2:
			assert.Equal(t, "00:11:22:33:44:55:66:77:88:99", e.GetEsi())
			assert.Equal(t, "00:50:56:aa:bb:cc", e.GetMac())
			assert.Equal(t, "52:54:00:00:00:01", a.GetRouterMac())
			assert.Equal(t, uint32(3), a.GetMacMobility())
			assert.Equal(t, uint32(32), u.Routes[0].GetPrefixLen())
			assert.Equal(t, []string{"65000:10010", "65000:50001"}, a.GetRouteTargets())
		case 3:
			assert.Contains(t, a.GetPmsiTunnel(), "ingress-repl")
		case 5:
			assert.Equal(t, "2001:db8:1::1", e.GetGateway())
		}
	}
}

func TestAddPathKeepsPathIDs(t *testing.T) {
	n := testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix("198.51.100.0/24")))
	attrs := append(testbgp.Path(65001), testbgp.Must(bgp.NewPathAttributeNextHop(netip.MustParseAddr("192.0.2.1"))))
	opt := &bgp.MarshallingOption{AddPath: map[bgp.Family]bgp.BGPAddPathMode{bgp.RF_IPv4_UC: bgp.BGP_ADD_PATH_BOTH}}
	u := parse(t, bgp.NewBGPUpdateMessage(nil, attrs, []bgp.PathNLRI{{NLRI: n, ID: 1}, {NLRI: n, ID: 2}}), opt)
	require.Len(t, u.Routes, 2)
	assert.Equal(t, uint32(1), u.Routes[0].GetPathId())
	assert.Equal(t, uint32(2), u.Routes[1].GetPathId())
}

func TestEndOfRib(t *testing.T) {
	for _, name := range bgpdecode.AllFamilies() {
		f, err := bgpdecode.ParseFamily(name)
		require.NoError(t, err)
		assert.Equal(t, name, parse(t, bgp.NewEndOfRib(f)).EndOfRib)
	}
	_, err := bgpdecode.ParseFamily("ipx")
	assert.Error(t, err)
}

func TestAS4PathReconstruction(t *testing.T) {
	seq := func(as ...uint16) *bgp.AsPathParam {
		return bgp.NewAsPathParam(bgp.BGP_ASPATH_ATTR_TYPE_SEQ, as)
	}
	upd := func(path *bgp.AsPathParam, as4 ...uint32) *bgpdecode.Update {
		attrs := []bgp.PathAttributeInterface{
			bgp.NewPathAttributeOrigin(0),
			bgp.NewPathAttributeAsPath([]bgp.AsPathParamInterface{path}),
			testbgp.Must(bgp.NewPathAttributeNextHop(netip.MustParseAddr("192.0.2.1"))),
			bgp.NewPathAttributeAs4Path([]*bgp.As4PathParam{bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_SEQ, as4)}),
			testbgp.Must(bgp.NewPathAttributeAs4Aggregator(4200000001, netip.MustParseAddr("192.0.2.2"))),
		}
		n := testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix("198.51.100.0/24")))
		return bgpdecode.FromUpdate(&bgp.BGPUpdate{PathAttributes: attrs, NLRI: []bgp.PathNLRI{{NLRI: n}}})
	}
	u := upd(seq(65001, 23456, 23456), 4200000001, 4200000002)
	assert.Equal(t, "65001 4200000001 4200000002", u.Attributes.GetAsPath())
	assert.Equal(t, uint32(4200000002), u.Attributes.GetOriginAs())
	assert.Equal(t, "4200000001 192.0.2.2", u.Attributes.GetAggregator())
	// An AS4_PATH longer than AS_PATH is ignored.
	assert.Equal(t, "65001", upd(seq(65001), 1, 2, 3).Attributes.GetAsPath())
}

func TestRFC7606(t *testing.T) {
	attrs := func(origin ...byte) []byte {
		b := append([]byte{0x40, 1, byte(len(origin))}, origin...)
		b = append(b, 0x40, 2, 0)
		return append(b, 0x40, 3, 4, 192, 0, 2, 1)
	}
	body := func(attrs []byte) []byte {
		b := []byte{0, 0, 0, byte(len(attrs))}
		b = append(b, attrs...)
		return append(b, 24, 198, 51, 100)
	}
	run := func(b []byte) (*bgpdecode.Update, error) {
		return bgpdecode.Parse(&bgp.BGPHeader{Type: bgp.BGP_MSG_UPDATE, Len: uint16(len(b) + bgp.BGP_HEADER_LENGTH)}, b, &bgp.MarshallingOption{})
	}
	u, err := run(body(attrs(0)))
	require.NoError(t, err)
	assert.False(t, u.Routes[0].GetWithdrawn())

	u, err = run(body(attrs(0, 0))) // ORIGIN with a bad length.
	require.NoError(t, err, "a damaged attribute must not cost the session")
	assert.NotEmpty(t, u.Malformed)
	require.Len(t, u.Routes, 1)
	assert.True(t, u.Routes[0].GetWithdrawn())
	assert.Nil(t, u.Attributes)

	_, err = run([]byte{0, 200, 0, 0}) // Framing is lost; nothing can be trusted.
	require.ErrorIs(t, err, bgpdecode.ErrSessionReset)
	_, err = bgpdecode.Parse(&bgp.BGPHeader{Type: bgp.BGP_MSG_KEEPALIVE, Len: bgp.BGP_HEADER_LENGTH}, nil, &bgp.MarshallingOption{})
	require.ErrorIs(t, err, bgpdecode.ErrSessionReset)
}

func FuzzParse(f *testing.F) {
	for _, c := range testbgp.Cases() {
		attrs := append(testbgp.Path(65001), c.Attrs...)
		attrs = append(attrs, testbgp.Must(bgp.NewPathAttributeMpReachNLRI(c.Family, []bgp.PathNLRI{{NLRI: c.NLRI}}, netip.MustParseAddr(c.NextHop))))
		b, err := bgp.NewBGPUpdateMessage(nil, attrs, nil).Serialize()
		require.NoError(f, err)
		f.Add(b[bgp.BGP_HEADER_LENGTH:])
	}
	f.Fuzz(func(_ *testing.T, b []byte) {
		if len(b) > 60000 {
			return
		}
		h := &bgp.BGPHeader{Type: bgp.BGP_MSG_UPDATE, Len: uint16(len(b) + bgp.BGP_HEADER_LENGTH)}
		u, err := bgpdecode.Parse(h, b, &bgp.MarshallingOption{})
		if err == nil && u == nil {
			panic("no update and no error")
		}
	})
}
