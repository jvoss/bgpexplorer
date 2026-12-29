package bmp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobmp "github.com/osrg/gobgp/v4/pkg/packet/bmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/bmp"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

var (
	quiet = slog.New(slog.NewTextHandler(io.Discard, nil))
	ip    = netip.MustParseAddr
)

func start(t *testing.T, h speaker.Handler, routers ...bmp.Router) *bmp.Station {
	t.Helper()
	s := bmp.New(routers, h, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, s.Listen(ctx, "127.0.0.1:0"))
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return s
}

func lo(name string) bmp.Router {
	return bmp.Router{Name: name, Prefix: netip.MustParsePrefix("127.0.0.1/32")}
}

// TestGoBGPAsMonitoredRouter runs a real daemon with a real upstream and has
// it export every route type over BMP.
func TestGoBGPAsMonitoredRouter(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("rr1"))

	// The monitored router accepts one session from an upstream daemon. BMP
	// reports received routes, so the upstream originates them.
	var families []bgp.Family
	for _, n := range bgpdecode.AllFamilies() {
		f, err := bgpdecode.ParseFamily(n)
		require.NoError(t, err)
		families = append(families, f)
	}
	port := freePort(t)
	router := testbgp.Start(t, testbgp.Options{ASN: 65000, RouterID: "10.255.0.100", ListenPort: port})
	addr, ok := st.Addrs()[0].(*net.TCPAddr)
	require.True(t, ok)
	require.NoError(t, router.AddBmp(t.Context(), &api.AddBmpRequest{
		Address: "127.0.0.1", Port: uint32(addr.Port), SysName: "ignored",
		Policy: api.AddBmpRequest_MONITORING_POLICY_PRE,
	}))
	var afs []*api.AfiSafi
	for _, f := range families {
		afs = append(afs, &api.AfiSafi{Config: &api.AfiSafiConfig{Enabled: true,
			Family: &api.Family{Afi: api.Family_Afi(f.Afi()), Safi: api.Family_Safi(f.Safi())}}})
	}
	require.NoError(t, router.AddPeer(t.Context(), &api.AddPeerRequest{Peer: &api.Peer{
		Conf: &api.PeerConf{NeighborAddress: "127.0.0.31", PeerAsn: 65000}, Transport: &api.Transport{PassiveMode: true}, AfiSafis: afs,
	}}))
	up := testbgp.Start(t, testbgp.Options{ASN: 65000, CollectorASN: 65000, RouterID: "10.255.0.31", LocalAddress: "127.0.0.31",
		Collector: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, Families: families})

	testbgp.Eventually(t, "monitored peer", func() bool { return len(rec.Ups()) > 0 })
	p := rec.Ups()[0]
	assert.Equal(t, "bmp", p.GetSource())
	assert.Equal(t, "rr1", p.GetRouterName(), "a configured name beats sysName")
	assert.Equal(t, "127.0.0.31", p.GetAddress())
	assert.Equal(t, "adj-in-pre", p.GetRib())
	assert.ElementsMatch(t, bgpdecode.AllFamilies(), p.GetFamilies())

	for _, c := range testbgp.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			name, _ := bgpdecode.FamilyName(c.Family)
			up.Announce(c.Family, c.NLRI, c.NextHop, append(testbgp.Path(65001), c.Attrs...)...)
			testbgp.Eventually(t, "announcement", func() bool {
				_, ok := rec.Find(name, c.WantRD, c.WantNLRI, false)
				return ok
			})
			got, _ := rec.Find(name, c.WantRD, c.WantNLRI, false)
			assert.Equal(t, c.WantLabels, got.Route.GetLabels())
			up.Withdraw(c.Family, c.NLRI)
			testbgp.Eventually(t, "withdrawal", func() bool {
				_, ok := rec.Find(name, c.WantRD, c.WantNLRI, true)
				return ok
			})
		})
	}
	require.NoError(t, up.StopBgp(t.Context(), &api.StopBgpRequest{}))
	testbgp.Eventually(t, "peer down", func() bool { return len(rec.Reasons()) > 0 })
}

func freePort(t *testing.T) int {
	t.Helper()
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func dial(t *testing.T, s *bmp.Station) net.Conn {
	t.Helper()
	d := net.Dialer{}
	c, err := d.DialContext(t.Context(), "tcp", s.Addrs()[0].String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func send(t *testing.T, c net.Conn, msgs ...*gobmp.BMPMessage) {
	t.Helper()
	for _, m := range msgs {
		b, err := m.Serialize()
		require.NoError(t, err)
		_, err = c.Write(b)
		require.NoError(t, err)
	}
}

func open(id string, mode bgp.BGPAddPathMode) *bgp.BGPMessage {
	return testbgp.Must(bgp.NewBGPOpenMessage(65001, 90, ip(id), []bgp.OptionParameterInterface{
		bgp.NewOptionParameterCapability([]bgp.ParameterCapabilityInterface{
			bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC), bgp.NewCapFourOctetASNumber(4200000001),
			bgp.NewCapAddPath([]*bgp.CapAddPathTuple{bgp.NewCapAddPathTuple(bgp.RF_IPv4_UC, mode)}),
		})}))
}

func update(id uint32) (*bgp.BGPMessage, *bgp.MarshallingOption) {
	n := testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix("203.0.113.0/24")))
	attrs := append(testbgp.Path(65001), testbgp.Must(bgp.NewPathAttributeNextHop(ip("192.0.2.1"))))
	return bgp.NewBGPUpdateMessage(nil, attrs, []bgp.PathNLRI{{NLRI: n, ID: id}}),
		&bgp.MarshallingOption{AddPath: map[bgp.Family]bgp.BGPAddPathMode{bgp.RF_IPv4_UC: bgp.BGP_ADD_PATH_BOTH}}
}

func monitoring(t *testing.T, ph *gobmp.BMPPeerHeader, u *bgp.BGPMessage, opt *bgp.MarshallingOption) *gobmp.BMPMessage {
	t.Helper()
	m := gobmp.NewBMPRouteMonitoring(*ph, nil)
	body, ok := m.Body.(*gobmp.BMPRouteMonitoring)
	require.True(t, ok)
	body.BGPUpdatePayload = testbgp.Must(u.Serialize(opt))
	return m
}

func TestViewsAddPathAndVRF(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, bmp.Router{Prefix: netip.MustParsePrefix("127.0.0.0/8")})
	c := dial(t, st)
	now := float64(time.Now().Unix())
	rd := uint64(65000)<<32 | 42 // Type 0 RD 65000:42.
	pre := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_L3VPN, 0, rd, ip("192.0.2.1"), 65001, ip("10.0.0.1"), now)
	post := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_L3VPN, gobmp.BMP_PEER_FLAG_POST_POLICY, rd, ip("192.0.2.1"), 65001, ip("10.0.0.1"), now)
	u, opt := update(7)
	send(t, c,
		gobmp.NewBMPInitiation([]gobmp.BMPInfoTLVInterface{gobmp.NewBMPInfoTLVString(gobmp.BMP_INIT_TLV_TYPE_SYS_NAME, "pe1.lab")}),
		gobmp.NewBMPPeerUpNotification(*pre, ip("192.0.2.2"), 179, 40000,
			open("10.0.0.9", bgp.BGP_ADD_PATH_RECEIVE), open("10.0.0.1", bgp.BGP_ADD_PATH_SEND)),
		monitoring(t, pre, u, opt),
		// No Peer Up of its own: it has to inherit Add-Path from its sibling.
		monitoring(t, post, u, opt),
		monitoring(t, pre, bgp.NewEndOfRib(bgp.RF_IPv4_UC), nil),
	)
	testbgp.Eventually(t, "end of rib", func() bool { return len(rec.EORs()) == 1 })
	require.Len(t, rec.All(), 2)
	for i, rib := range []string{"adj-in-pre", "adj-in-post"} {
		r := rec.All()[i]
		assert.Equal(t, rib, r.Peer.GetRib())
		assert.Equal(t, uint32(7), r.Route.GetPathId())
		assert.Equal(t, "65000:42", r.Peer.GetDistinguisher())
		assert.Equal(t, "pe1.lab", r.Peer.GetRouterName())
		assert.Equal(t, uint32(4200000001), r.Peer.GetLocalAsn())
	}
	assert.NotEqual(t, rec.All()[0].Peer.GetId(), rec.All()[1].Peer.GetId())

	send(t, c, gobmp.NewBMPPeerDownNotification(*pre, gobmp.BMP_PEER_DOWN_REASON_REMOTE_NO_NOTIFICATION, nil, nil))
	testbgp.Eventually(t, "both views down", func() bool { return len(rec.Reasons()) == 2 })
	assert.Equal(t, "peer closed the session", rec.Reasons()[0])
}

// FRR numbers the VRFs that have no distinguisher, and names them only in the
// Peer Up of their Loc-RIB.
func TestNameOfVRF(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("r1"))
	c := dial(t, st)
	u, _ := update(0)
	name := func(text string) gobmp.BMPInfoTLVInterface {
		return gobmp.NewBMPInfoTLVString(gobmp.BMP_INIT_TLV_TYPE_VRF_TABLE_NAME, text)
	}
	for i, x := range []struct {
		vrf       uint64
		tlv, want string
	}{
		{5, "AS1050", "AS1050"},
		{6, " a\"b\x00\xffc\n", "abc"},
		{7, strings.Repeat("x", 300), strings.Repeat("x", 100)},
		{0, "global", ""}, // Of the global table, which has no other name.
	} {
		own := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_LOCAL_RIB, 0, x.vrf, ip("0.0.0.0"), 65000, ip("10.0.0.9"), 0)
		from := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_L3VPN, 0, x.vrf, ip("192.0.2.1"), 1050, ip("10.0.0.1"), 0)
		send(t, c,
			gobmp.NewBMPPeerUpNotification(*own, ip("0.0.0.0"), 0, 0, open("10.0.0.9", 0), open("10.0.0.9", 0), name(x.tlv)),
			monitoring(t, own, u, nil),
			// The table of a neighbor in the same VRF has no name of its own.
			gobmp.NewBMPPeerUpNotification(*from, ip("192.0.2.2"), 179, 40000, open("10.0.0.9", 0), open("10.0.0.1", 0)),
			monitoring(t, from, u, nil),
		)
		testbgp.Eventually(t, "routes", func() bool { return len(rec.All()) == 2*i+2 })
		for _, r := range rec.All()[2*i:] {
			assert.Equal(t, x.want, r.Peer.GetVrfName(), r.Peer.GetRib())
		}
	}
}

func TestWhyASessionWentDown(t *testing.T) {
	rec := &testbgp.Recorder{}
	c := dial(t, start(t, rec, lo("r")))
	u, _ := update(0)
	ph := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	limit := bgp.NewBGPNotificationMessage(6, 1, []byte{0, 1, 1, 0, 0, 3, 232})
	for i, x := range []struct {
		reason uint8
		pdu    *bgp.BGPMessage
		data   []byte
		want   string
	}{
		{gobmp.BMP_PEER_DOWN_REASON_REMOTE_BGP_NOTIFICATION, limit, nil, "peer sent a notification: maximum number of prefixes reached, 1000 for ipv4-unicast (code 6/1)"},
		{gobmp.BMP_PEER_DOWN_REASON_LOCAL_BGP_NOTIFICATION, limit, nil, "router sent a notification: maximum number of prefixes reached, 1000 for ipv4-unicast (code 6/1)"},
		{gobmp.BMP_PEER_DOWN_REASON_REMOTE_BGP_NOTIFICATION, nil, nil, "peer sent a notification"},
		{gobmp.BMP_PEER_DOWN_REASON_REMOTE_BGP_NOTIFICATION, bgp.NewBGPKeepAliveMessage(), nil, "peer sent a notification"},
		{gobmp.BMP_PEER_DOWN_REASON_LOCAL_NO_NOTIFICATION, nil, []byte{0, 18}, "router closed the session: the TCP connection failed"},
		{gobmp.BMP_PEER_DOWN_REASON_LOCAL_NO_NOTIFICATION, nil, []byte{0, 99}, "router closed the session (event 99)"},
		{gobmp.BMP_PEER_DOWN_REASON_LOCAL_NO_NOTIFICATION, nil, []byte{0, 0}, "router closed the session"},
		{gobmp.BMP_PEER_DOWN_REASON_LOCAL_NO_NOTIFICATION, nil, nil, "router closed the session"},
	} {
		send(t, c, monitoring(t, ph, u, nil), gobmp.NewBMPPeerDownNotification(*ph, x.reason, x.pdu, x.data))
		testbgp.Eventually(t, "peer down", func() bool { return len(rec.Reasons()) == i+1 })
		assert.Equal(t, x.want, rec.Reasons()[i])
		assert.Equal(t, speaker.Gone, rec.Ends()[i], "the router dropped those routes")
	}
}

func TestDescriptionAndSoftware(t *testing.T) {
	rec := &testbgp.Recorder{}
	c := dial(t, start(t, rec, lo("r")))
	u, _ := update(0)
	pre := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	post := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, gobmp.BMP_PEER_FLAG_POST_POLICY, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	send(t, c,
		gobmp.NewBMPInitiation([]gobmp.BMPInfoTLVInterface{gobmp.NewBMPInfoTLVString(gobmp.BMP_INIT_TLV_TYPE_SYS_DESCR, "Router OS\r\nVersion 7\x00"+strings.Repeat("x", 500))}),
		gobmp.NewBMPPeerUpNotification(*pre, ip("192.0.2.2"), 179, 40000, open("10.0.0.9", 0), open("10.0.0.1", 0),
			gobmp.NewBMPInfoTLVString(gobmp.BMP_INIT_TLV_TYPE_STRING, " Transit\n to Example ")),
		monitoring(t, post, u, nil),
	)
	testbgp.Eventually(t, "both views", func() bool { return len(rec.Ups()) == 2 })
	for _, p := range rec.Ups() {
		assert.Equal(t, "Transit to Example", p.GetDescription(), p.GetRib())
		assert.Regexp(t, "^Router OS Version 7x{181}$", p.GetSoftware())
	}
}

func TestWhatTheRouterCounts(t *testing.T) {
	rec := &testbgp.Recorder{}
	c := dial(t, start(t, rec, lo("r")))
	u, _ := update(0)
	view := func(typ, flags uint8) *gobmp.BMPPeerHeader {
		return gobmp.NewBMPPeerHeader(typ, flags, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	}
	pre, post := view(gobmp.BMP_PEER_TYPE_GLOBAL, 0), view(gobmp.BMP_PEER_TYPE_GLOBAL, gobmp.BMP_PEER_FLAG_POST_POLICY)
	own := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_LOCAL_RIB, 0, 0, ip("0.0.0.0"), 65000, ip("10.0.0.9"), 0)
	report := func(ph *gobmp.BMPPeerHeader, stats ...gobmp.BMPStatsTLVInterface) *gobmp.BMPMessage {
		return gobmp.NewBMPStatisticsReport(*ph, stats)
	}
	n32, n64, family := gobmp.NewBMPStatsTLV32, gobmp.NewBMPStatsTLV64, gobmp.NewBMPStatsTLVPerAfiSafi64
	raw := func(ph *gobmp.BMPPeerHeader, tlvs ...byte) {
		b, err := report(ph).Serialize()
		require.NoError(t, err)
		b = append(b, tlvs...)
		b[4] = byte(len(b))
		_, err = c.Write(b)
		require.NoError(t, err)
	}
	send(t, c,
		report(pre, n32(0, 1)), // Of a session that nobody announced.
		monitoring(t, pre, u, nil), monitoring(t, post, u, nil), monitoring(t, own, u, nil),
		report(pre, n32(0, 5), n32(1, 99), n32(4, 6), n32(5, 7), n32(3, 8), n32(6, 9), n64(7, 1000), n64(8, 900),
			family(9, 1, 1, 600), family(9, 77, 77, 1), family(20, 1, 1, 0), family(21, 2, 1, 400), n32(65531, 3)),
		report(own, n64(8, 70), family(10, 1, 1, 60)),
		report(pre, n32(1, 99)), // Nothing that we show.
	)
	// A length that does not fit the type, a type nobody knows, and a value that is cut off.
	raw(pre, 0, 0, 0, 2, 1, 1, 0x70, 0, 0, 3, 1, 1, 1, 0, 0, 0, 4, 0, 0, 0, 44, 0, 7, 0, 8, 1)
	testbgp.Eventually(t, "counts", func() bool { return len(rec.Counted()) == 4 })

	got := map[string][]string{}
	for _, x := range rec.Counted() {
		for _, n := range x.Counts {
			got[x.Peer.GetRib()] = append(got[x.Peer.GetRib()], strings.TrimSpace(fmt.Sprintf("%s %d %s", n.GetKind(), n.GetValue(), n.GetFamily())))
		}
	}
	assert.Equal(t, map[string][]string{
		"adj-in-pre": {"rejected 5", "as-loop 6", "originator-loop 7", "cluster-loop 8", "confederation-loop 9", "table 1000", "used 900",
			"table 600 ipv4-unicast", "rejected 44"},
		"adj-in-post": {"table 400 ipv6-unicast"},
		"loc-rib":     {"table 70", "table 60 ipv4-unicast"},
	}, got)
}

func TestLocRIBAndSessionLoss(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("r"))
	c := dial(t, st)
	u, _ := update(0)
	for _, h := range []struct{ typ, flags uint8 }{
		{gobmp.BMP_PEER_TYPE_LOCAL_RIB, 0},
		{gobmp.BMP_PEER_TYPE_GLOBAL, gobmp.BMP_PEER_FLAG_ADJ_RIB_TYP},
		{gobmp.BMP_PEER_TYPE_GLOBAL, gobmp.BMP_PEER_FLAG_ADJ_RIB_TYP | gobmp.BMP_PEER_FLAG_POST_POLICY},
	} {
		ph := gobmp.NewBMPPeerHeader(h.typ, h.flags, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
		send(t, c, monitoring(t, ph, u, nil))
	}
	testbgp.Eventually(t, "routes", func() bool { return len(rec.All()) == 3 })
	assert.Equal(t, "loc-rib", rec.All()[0].Peer.GetRib())
	assert.Equal(t, rec.All()[0].Peer.GetRouter(), rec.All()[0].Peer.GetAddress(), "the Loc-RIB has no neighbor")
	assert.Equal(t, "adj-out-pre", rec.All()[1].Peer.GetRib())
	assert.Equal(t, "adj-out-post", rec.All()[2].Peer.GetRib())
	require.NoError(t, c.Close())
	testbgp.Eventually(t, "views go down with the session", func() bool { return len(rec.Reasons()) == 3 })
	assert.Equal(t, []speaker.End{speaker.Broken, speaker.Broken, speaker.Broken}, rec.Ends())
}

func TestWhatEndsAView(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("r"))
	c := dial(t, st)
	u, _ := update(0)
	ph := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	up := gobmp.NewBMPPeerUpNotification(*ph, ip("192.0.2.9"), 179, 1000, open("10.0.0.9", 0), open("10.0.0.1", 0))
	send(t, c, up, monitoring(t, ph, u, nil), up)
	testbgp.Eventually(t, "the neighbor starts again", func() bool { return len(rec.Ends()) == 1 })
	assert.Equal(t, speaker.Gone, rec.Ends()[0])
	send(t, c, monitoring(t, ph, u, nil))
	testbgp.Eventually(t, "the view is back", func() bool { return len(rec.Ups()) == 2 })
	require.NoError(t, st.SetRouters(nil))
	testbgp.Eventually(t, "the router is removed", func() bool { return len(rec.Ends()) == 2 })
	assert.Equal(t, speaker.Gone, rec.Ends()[1])
}

// nonsense is framed correctly, so the station can skip it.
var nonsense = [][]byte{
	{3, 0, 0, 0, 8, 0, 1, 2},
	append([]byte{3, 0, 0, 0, 48, 3}, make([]byte, 42)...),
	append([]byte{3, 0, 0, 0, 48, 0}, make([]byte, 42)...),
	{3, 0, 0, 0, 6, 99},
}

func TestNonsenseDoesNotEndTheSession(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("r"))
	c := dial(t, st)
	for _, b := range nonsense {
		_, err := c.Write(b)
		require.NoError(t, err)
	}
	u, _ := update(0)
	ph := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	send(t, c, monitoring(t, ph, u, nil))
	testbgp.Eventually(t, "the route after it", func() bool { return len(rec.All()) == 1 })
}

func TestStalledRouters(t *testing.T) {
	st := start(t, &testbgp.Recorder{}, lo("r"))
	st.SetTimeouts(100*time.Millisecond, 200*time.Millisecond)
	for name, b := range map[string][]byte{"says nothing": nil, "stops halfway": {3, 0, 0, 0, 48, 0, 1}, "falls silent": {3, 0, 0, 0, 6, 4}} {
		t.Run(name, func(t *testing.T) {
			c := dial(t, st)
			_, err := c.Write(b)
			require.NoError(t, err)
			require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
			_, err = c.Read(make([]byte, 1))
			assert.ErrorIs(t, err, io.EOF)
		})
	}
	// Three short sessions were enough. The next one costs a pause.
	c := dial(t, st)
	require.NoError(t, c.Close())
	require.Eventually(t, func() bool {
		c := dial(t, st)
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		_, err := c.Read(make([]byte, 1))
		return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
	}, 5*time.Second, 10*time.Millisecond, "a router that keeps reconnecting is refused")
}

// limited refuses routes after the first, like a peer over its prefix limit.
type limited struct{ testbgp.Recorder }

func (l *limited) Update(p *pb.Peer, a *pb.Attributes, rs []*pb.Route) error {
	if len(l.All()) > 0 {
		return speaker.ErrMaxPrefixes
	}
	return l.Recorder.Update(p, a, rs)
}

func TestPeerOverItsLimitStaysClosed(t *testing.T) {
	rec := &limited{}
	st := start(t, rec, lo("r"))
	c := dial(t, st)
	u, _ := update(0)
	a := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	for range 20 {
		send(t, c, monitoring(t, a, u, nil))
	}
	testbgp.Eventually(t, "the peer closes", func() bool { return len(rec.Reasons()) == 1 })
	b := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.2"), 65002, ip("10.0.0.2"), 0)
	send(t, c, monitoring(t, b, u, nil))
	testbgp.Eventually(t, "another peer opens", func() bool { return len(rec.Ups()) == 2 })
	assert.Equal(t, "192.0.2.1", rec.Ups()[0].GetAddress())
}

func TestHostileInput(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("r"))
	for name, b := range map[string][]byte{
		"wrong version":    {2, 0, 0, 0, 6, 4},
		"huge length":      {3, 0xff, 0xff, 0xff, 0xff, 0},
		"tiny length":      {3, 0, 0, 0, 1, 0},
		"termination":      {3, 0, 0, 0, 6, 5},
		"endless nonsense": bytes.Repeat([]byte{3, 0, 0, 0, 8, 0, 1, 2}, 1002),
	} {
		t.Run(name, func(t *testing.T) {
			c := dial(t, start(t, rec, lo("r"))) // Bad sessions add up against a router.
			_, err := c.Write(b)
			require.NoError(t, err)
			require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
			_, err = c.Read(make([]byte, 1))
			require.ErrorIs(t, err, io.EOF, "the station must close the session")
		})
	}
	require.NoError(t, st.SetRouters(nil))
	c := dial(t, st)
	_, err := c.Read(make([]byte, 1))
	assert.Error(t, err, "an unlisted router is refused")
}

// Few routers say in the Peer Up that they will send the Adj-RIB-Out too.
func TestAddPathByDirection(t *testing.T) {
	rec := &testbgp.Recorder{}
	st := start(t, rec, lo("rr"))
	c := dial(t, st)
	in := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, 0, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	out := gobmp.NewBMPPeerHeader(gobmp.BMP_PEER_TYPE_GLOBAL, gobmp.BMP_PEER_FLAG_ADJ_RIB_TYP, 0, ip("192.0.2.1"), 65001, ip("10.0.0.1"), 0)
	u, opt := update(7)
	plain, _ := update(0)
	send(t, c, gobmp.NewBMPPeerUpNotification(*in, ip("192.0.2.2"), 179, 40000,
		open("10.0.0.9", bgp.BGP_ADD_PATH_SEND), open("10.0.0.1", bgp.BGP_ADD_PATH_RECEIVE)),
		monitoring(t, out, u, opt), monitoring(t, in, plain, nil))
	testbgp.Eventually(t, "both routes", func() bool { return len(rec.All()) == 2 })
	assert.Equal(t, uint32(7), rec.All()[0].Route.GetPathId())
	assert.Equal(t, "203.0.113.0/24", rec.All()[0].Route.GetNlri())
	assert.Zero(t, rec.All()[1].Route.GetPathId())
}

func TestSeveralAddresses(t *testing.T) {
	s := bmp.New(nil, &testbgp.Recorder{}, quiet)
	require.Error(t, s.Listen(t.Context(), "127.0.0.1:0", "192.0.2.1:0"), "all or none")
	require.NoError(t, s.Listen(t.Context(), "127.0.0.1:0", "[::1]:0"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- s.Serve(ctx) }()
	require.Len(t, s.Addrs(), 2)
	for _, a := range s.Addrs() {
		d := net.Dialer{}
		c, err := d.DialContext(t.Context(), "tcp", a.String())
		require.NoError(t, err)
		_, err = c.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.EOF, "it is not on the list, but somebody answers")
		_ = c.Close()
	}
	cancel()
	require.NoError(t, <-done)
}

// Every kind of address goes through one listener, as in a container.
func TestMD5(t *testing.T) {
	entry := func(name, prefix, password string) bmp.Router {
		return bmp.Router{Name: name, Prefix: netip.MustParsePrefix(prefix), Password: password}
	}
	rec := &testbgp.Recorder{}
	st := bmp.New([]bmp.Router{entry("one", "127.0.0.31/32", "s3cret"), entry("", "127.0.31.0/24", "range-key"), entry("six", "::1/128", "six-key"), entry("open", "127.0.0.33/32", "")}, rec, slog.New(slog.DiscardHandler))
	require.NoError(t, st.Listen(t.Context(), ":0"))
	go func() { _ = st.Serve(t.Context()) }()
	port := st.Addrs()[0].(*net.TCPAddr).Port
	// gets tells whether a router with this address and key is let in.
	gets := func(from, key string) bool {
		to := "127.0.0.1"
		if strings.Contains(from, ":") {
			to = "::1"
		}
		d := net.Dialer{Timeout: 700 * time.Millisecond, LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}, Control: func(_, _ string, c syscall.RawConn) error {
			if key == "" {
				return nil
			}
			sig := &unix.TCPMD5Sig{Keylen: uint16(len(key))}
			copy(sig.Key[:], key)
			if a := netip.MustParseAddr(to); a.Is6() {
				sig.Addr.Family = unix.AF_INET6
				copy(sig.Addr.Data[6:], a.AsSlice())
			} else {
				sig.Addr.Family = unix.AF_INET
				copy(sig.Addr.Data[2:], a.AsSlice())
			}
			var err error
			return errors.Join(c.Control(func(fd uintptr) { err = unix.SetsockoptTCPMD5Sig(int(fd), unix.IPPROTO_TCP, unix.TCP_MD5SIG, sig) }), err)
		}}
		d.SetMultipathTCP(false)
		c, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(to, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		_, err = c.Read(make([]byte, 1))
		_ = c.Close()
		return errors.Is(err, os.ErrDeadlineExceeded) // Not closed, so it was accepted.
	}
	for _, x := range []struct {
		from, key string
		want      bool
	}{
		{"127.0.0.31", "s3cret", true},
		{"127.0.0.31", "wrong", false},
		{"127.0.0.31", "", false},
		{"127.0.31.9", "range-key", true},
		{"127.0.31.9", "", false},
		{"::1", "six-key", true},
		{"::1", "", false},
		{"127.0.0.33", "", true},
	} {
		assert.Equal(t, x.want, gets(x.from, x.key), "from %s with %q", x.from, x.key)
	}
	require.NoError(t, st.SetRouters([]bmp.Router{entry("one", "127.0.0.31/32", "changed"), entry("", "127.0.31.0/24", "")}))
	assert.True(t, gets("127.0.0.31", "changed"))
	assert.False(t, gets("127.0.0.31", "s3cret"))
	assert.True(t, gets("127.0.31.9", ""), "no password any more")
	require.NoError(t, st.SetRouters(nil))
}

// Linux has little room for keys on a socket.
func TestTooManyPasswords(t *testing.T) {
	many := func(password string) []bmp.Router {
		rs := make([]bmp.Router, 0, 5000)
		for i := range 5000 {
			rs = append(rs, bmp.Router{Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{127, 1, byte(i >> 8), byte(i)}), 32), Password: password})
		}
		return rs
	}
	st := bmp.New([]bmp.Router{{Prefix: netip.MustParsePrefix("127.0.0.41/32"), Password: "s3cret"}}, &testbgp.Recorder{}, slog.New(slog.DiscardHandler))
	require.NoError(t, st.Listen(t.Context(), "127.0.0.1:0"))
	go func() { _ = st.Serve(t.Context()) }()
	err := st.SetRouters(many("x"))
	if err == nil {
		t.Skip("this machine has room for them")
	}
	require.ErrorContains(t, err, "net.core.optmem_max")
	gets := func(from string) bool {
		d := net.Dialer{Timeout: 700 * time.Millisecond, LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
		c, err := d.DialContext(t.Context(), "tcp", st.Addrs()[0].String())
		if err != nil {
			return false
		}
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		_, err = c.Read(make([]byte, 1))
		_ = c.Close()
		return errors.Is(err, os.ErrDeadlineExceeded)
	}
	assert.False(t, gets("127.0.0.41"), "the entry that is still in use still needs its password")
	require.NoError(t, st.SetRouters(many("")))
	for i := range 5000 {
		if i%100 == 0 {
			assert.True(t, gets(fmt.Sprintf("127.1.%d.%d", i>>8, i&255)), "no key is left behind")
		}
	}
}
