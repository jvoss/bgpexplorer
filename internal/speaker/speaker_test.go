package speaker_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

const asn = 65000

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func allFamilies(t *testing.T) []bgp.Family {
	t.Helper()
	var out []bgp.Family
	for _, n := range bgpdecode.AllFamilies() {
		f, err := bgpdecode.ParseFamily(n)
		require.NoError(t, err)
		out = append(out, f)
	}
	return out
}

func start(t *testing.T, rec *testbgp.Recorder, neighbors ...speaker.Neighbor) *speaker.Speaker {
	t.Helper()
	return startLogging(t, rec, quiet, neighbors...)
}

func startLogging(t *testing.T, rec *testbgp.Recorder, log *slog.Logger, neighbors ...speaker.Neighbor) *speaker.Speaker {
	t.Helper()
	cfg := speaker.Config{
		ASN: asn, RouterID: netip.MustParseAddr("10.0.0.254"),
		Listen: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:0")}, Neighbors: neighbors,
	}
	require.NoError(t, cfg.Validate())
	s := speaker.New(cfg, rec, log)
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, s.Listen(ctx))
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return s
}

func neighbor(t *testing.T, addr string) speaker.Neighbor {
	t.Helper()
	return speaker.Neighbor{Name: "r1", Prefix: netip.MustParsePrefix(addr), ASN: asn, Families: allFamilies(t)}
}

// TestEveryRouteTypeFromGoBGP is the main interoperability test: a real daemon
// announces and withdraws each route type over a real TCP session.
func TestEveryRouteTypeFromGoBGP(t *testing.T) {
	rec := &testbgp.Recorder{}
	s := start(t, rec, neighbor(t, "127.0.0.11/32"))
	p := testbgp.Start(t, testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.1",
		LocalAddress: "127.0.0.11", Collector: s.Addrs()[0], Families: allFamilies(t)})
	testbgp.Eventually(t, "session", func() bool { return len(rec.Ups()) == 1 })
	up := rec.Ups()[0]
	assert.Equal(t, uint32(asn), up.GetAsn())
	assert.Equal(t, "10.255.0.1", up.GetBgpId())
	assert.ElementsMatch(t, bgpdecode.AllFamilies(), up.GetFamilies())

	for _, c := range testbgp.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			name, _ := bgpdecode.FamilyName(c.Family)
			p.Announce(c.Family, c.NLRI, c.NextHop, append(testbgp.Path(65001, 65002), c.Attrs...)...)
			testbgp.Eventually(t, "announcement", func() bool {
				_, ok := rec.Find(name, c.WantRD, c.WantNLRI, false)
				return ok
			})
			got, _ := rec.Find(name, c.WantRD, c.WantNLRI, false)
			assert.Equal(t, c.WantLabels, got.Route.GetLabels())
			assert.Equal(t, "65001 65002", got.Attrs.GetAsPath())
			assert.Equal(t, uint32(65002), got.Attrs.GetOriginAs())
			assert.Equal(t, c.NextHop, got.Attrs.GetNextHop())
			assert.Equal(t, uint32(100), got.Attrs.GetLocalPref())

			p.Withdraw(c.Family, c.NLRI)
			testbgp.Eventually(t, "withdrawal", func() bool {
				_, ok := rec.Find(name, c.WantRD, c.WantNLRI, true)
				return ok
			})
		})
	}
}

// Routers name an IPv6 next hop for an IPv4 route only if the other side has
// said that it understands (RFC 8950).
func TestIPv4OverIPv6NextHops(t *testing.T) {
	n := neighbor(t, "127.0.0.61/32")
	six := neighbor(t, "127.0.0.62/32")
	six.Families = []bgp.Family{bgp.RF_IPv6_UC}
	s := start(t, &testbgp.Recorder{}, n, six)
	told := func(src string) []bgp.Family {
		var out []bgp.Family
		for _, p := range dial(t, s, src).read().Body.(*bgp.BGPOpen).OptParams {
			for _, c := range p.(*bgp.OptionParameterCapability).Capability {
				if x, ok := c.(*bgp.CapExtendedNexthop); ok {
					for _, u := range x.Tuples {
						assert.EqualValues(t, bgp.AFI_IP6, u.NexthopAFI)
						out = append(out, bgp.NewFamily(u.NLRIAFI, uint8(u.NLRISAFI)))
					}
				}
			}
		}
		return out
	}
	assert.ElementsMatch(t, []bgp.Family{bgp.RF_IPv4_UC, bgp.RF_IPv4_MPLS, bgp.RF_IPv4_VPN}, told("127.0.0.61"))
	assert.Empty(t, told("127.0.0.62"))
}

func TestMD5(t *testing.T) {
	rec := &testbgp.Recorder{}
	n := neighbor(t, "127.0.0.12/32")
	n.Password = "s3cret"
	// A range with its own key, as used for dynamic peers.
	dyn := neighbor(t, "127.0.1.0/24")
	dyn.Password = "range-key"
	s := start(t, rec, n, dyn)
	opts := testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.2", LocalAddress: "127.0.0.12",
		Collector: s.Addrs()[0], Families: []bgp.Family{bgp.RF_IPv4_UC}}

	wrong := opts
	wrong.Password = "nope"
	bad := testbgp.Start(t, wrong)
	time.Sleep(2500 * time.Millisecond)
	assert.Empty(t, rec.Ups(), "the wrong key must not get a session")
	_ = bad.StopBgp(context.Background(), nil)

	opts.Password = "s3cret"
	testbgp.Start(t, opts)
	opts.Password, opts.LocalAddress, opts.RouterID = "range-key", "127.0.1.7", "10.255.0.3"
	testbgp.Start(t, opts)
	testbgp.Eventually(t, "both sessions", func() bool { return len(rec.Ups()) == 2 })
}

func TestAddPath(t *testing.T) {
	rec := &testbgp.Recorder{}
	n := neighbor(t, "127.0.0.13/32")
	n.AddPath = true
	s := start(t, rec, n)
	p := testbgp.Start(t, testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.4", LocalAddress: "127.0.0.13",
		Collector: s.Addrs()[0], Families: []bgp.Family{bgp.RF_IPv4_UC, bgp.RF_IPv4_VPN}, AddPath: true})
	testbgp.Eventually(t, "session", func() bool { return len(rec.Ups()) == 1 })
	pfx := testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix("203.0.113.0/24")))
	p.Announce(bgp.RF_IPv4_UC, pfx, "10.255.0.1", testbgp.Path(65001)...)
	testbgp.Eventually(t, "route", func() bool {
		r, ok := rec.Find(bgpdecode.IPv4Unicast, "", "203.0.113.0/24", false)
		return ok && r.Route.GetPathId() != 0
	})
}

func TestReloadAndShutdown(t *testing.T) {
	rec := &testbgp.Recorder{}
	n := neighbor(t, "127.0.0.14/32")
	s := start(t, rec, n)
	testbgp.Start(t, testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.5", LocalAddress: "127.0.0.14",
		Collector: s.Addrs()[0], Families: []bgp.Family{bgp.RF_IPv4_UC}})
	testbgp.Eventually(t, "session", func() bool { return len(rec.Ups()) == 1 })

	require.NoError(t, s.Reload([]speaker.Neighbor{n, neighbor(t, "127.0.0.15/32")}))
	time.Sleep(300 * time.Millisecond)
	assert.Empty(t, rec.Reasons(), "an unchanged neighbor keeps its session")

	require.Error(t, s.Reload([]speaker.Neighbor{n, n}), "an invalid reload is refused")
	require.NoError(t, s.Reload([]speaker.Neighbor{neighbor(t, "127.0.0.15/32")}))
	testbgp.Eventually(t, "session closed", func() bool { return len(rec.Reasons()) == 1 })
	assert.Equal(t, "neighbor configuration changed", rec.Reasons()[0])
	assert.Equal(t, speaker.Gone, rec.Ends()[0])
}

func TestMaxPrefixes(t *testing.T) {
	rec := &testbgp.Recorder{Limit: 1, Err: speaker.ErrMaxPrefixes}
	s := start(t, rec, neighbor(t, "127.0.0.16/32"))
	p := testbgp.Start(t, testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.6", LocalAddress: "127.0.0.16",
		Collector: s.Addrs()[0], Families: []bgp.Family{bgp.RF_IPv4_UC}})
	for _, x := range []string{"198.51.100.0/24", "203.0.113.0/24", "192.0.2.0/24"} {
		p.Announce(bgp.RF_IPv4_UC, testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix(x))), "10.255.0.1", testbgp.Path()...)
	}
	testbgp.Eventually(t, "session closed", func() bool { return len(rec.Reasons()) > 0 })
	assert.Contains(t, rec.Reasons()[0], "maximum number of prefixes")
	assert.Equal(t, speaker.Gone, rec.Ends()[0])
}

// raw is a hand-driven peer for cases a well-behaved daemon will not produce.
type raw struct {
	t *testing.T
	c net.Conn
}

func dial(t *testing.T, s *speaker.Speaker, src string) raw {
	t.Helper()
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}}
	c, err := d.DialContext(t.Context(), "tcp", s.Addrs()[0].String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return raw{t, c}
}

func (r raw) send(m *bgp.BGPMessage) {
	r.t.Helper()
	b, err := m.Serialize()
	require.NoError(r.t, err)
	_, err = r.c.Write(b)
	require.NoError(r.t, err)
}

func (r raw) read() *bgp.BGPMessage {
	r.t.Helper()
	require.NoError(r.t, r.c.SetReadDeadline(time.Now().Add(10*time.Second)))
	hb := make([]byte, bgp.BGP_HEADER_LENGTH)
	_, err := io.ReadFull(r.c, hb)
	require.NoError(r.t, err)
	h := &bgp.BGPHeader{}
	require.NoError(r.t, h.DecodeFromBytes(hb))
	body := make([]byte, int(h.Len)-len(hb))
	_, err = io.ReadFull(r.c, body)
	require.NoError(r.t, err)
	m, err := bgp.ParseBGPBody(h, body)
	require.NoError(r.t, err)
	return m
}

// notification skips keepalives and returns the peer's complaint.
func (r raw) notification() *bgp.BGPNotification {
	r.t.Helper()
	for {
		if n, ok := r.read().Body.(*bgp.BGPNotification); ok {
			return n
		}
	}
}

func open(as uint16, hold uint16, id string, caps ...bgp.ParameterCapabilityInterface) *bgp.BGPMessage {
	return testbgp.Must(bgp.NewBGPOpenMessage(as, hold, netip.MustParseAddr(id),
		[]bgp.OptionParameterInterface{bgp.NewOptionParameterCapability(caps)}))
}

// The router says that the session is over, not that its routes are gone.
func TestNobodyKnowsWhatBecameOfTheRoutes(t *testing.T) {
	bye := func(code uint8) func(raw) {
		return func(r raw) { r.send(bgp.NewBGPNotificationMessage(bgp.BGP_ERROR_CEASE, code, nil)) }
	}
	for name, end := range map[string]func(raw){
		"closed":        func(r raw) { _ = r.c.Close() },
		"shut down":     bye(bgp.BGP_ERROR_SUB_ADMINISTRATIVE_SHUTDOWN),
		"removed there": bye(bgp.BGP_ERROR_SUB_PEER_DECONFIGURED),
		"hold time":     func(raw) {},
		"nonsense":      func(r raw) { r.send(open(asn, 90, "10.0.0.1")) },
	} {
		t.Run(name, func(t *testing.T) {
			rec := &testbgp.Recorder{}
			r := dial(t, start(t, rec, neighbor(t, "127.0.0.43/32")), "127.0.0.43")
			r.establish(3)
			testbgp.Eventually(t, "session", func() bool { return len(rec.Ups()) == 1 })
			end(r)
			testbgp.Eventually(t, "its end", func() bool { return len(rec.Ends()) == 1 })
			assert.Equal(t, speaker.Broken, rec.Ends()[0], rec.Reasons()[0])
		})
	}
}

func TestOpenIsRefused(t *testing.T) {
	v4 := bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC)
	badVersion := open(asn, 90, "10.0.0.1", v4)
	badVersion.Body.(*bgp.BGPOpen).Version = 3
	cases := map[string]struct {
		msg  *bgp.BGPMessage
		code uint8
		sub  uint8
	}{
		"wrong ASN":          {open(65009, 90, "10.0.0.1", v4), bgp.BGP_ERROR_OPEN_MESSAGE_ERROR, bgp.BGP_ERROR_SUB_BAD_PEER_AS},
		"our own router ID":  {open(asn, 90, "10.0.0.254", v4), bgp.BGP_ERROR_OPEN_MESSAGE_ERROR, bgp.BGP_ERROR_SUB_BAD_BGP_IDENTIFIER},
		"short hold time":    {open(asn, 2, "10.0.0.1", v4), bgp.BGP_ERROR_OPEN_MESSAGE_ERROR, bgp.BGP_ERROR_SUB_UNACCEPTABLE_HOLD_TIME},
		"version 3":          {badVersion, bgp.BGP_ERROR_OPEN_MESSAGE_ERROR, bgp.BGP_ERROR_SUB_UNSUPPORTED_VERSION_NUMBER},
		"no common family":   {open(asn, 90, "10.0.0.1", bgp.NewCapMultiProtocol(bgp.RF_LS)), bgp.BGP_ERROR_OPEN_MESSAGE_ERROR, bgp.BGP_ERROR_SUB_UNSUPPORTED_CAPABILITY},
		"keepalive too soon": {bgp.NewBGPKeepAliveMessage(), bgp.BGP_ERROR_FSM_ERROR, 1},
	}
	rec := &testbgp.Recorder{}
	s := start(t, rec, neighbor(t, "127.0.0.0/24"))
	i := 20
	for name, c := range cases {
		i++
		src := netip.AddrFrom4([4]byte{127, 0, 0, byte(i)}).String()
		t.Run(name, func(t *testing.T) {
			r := dial(t, s, src)
			_, ok := r.read().Body.(*bgp.BGPOpen)
			require.True(t, ok)
			r.send(c.msg)
			n := r.notification()
			assert.Equal(t, c.code, n.ErrorCode)
			assert.Equal(t, c.sub, n.ErrorSubcode)
		})
	}
	assert.Empty(t, rec.Ups())
}

func (r raw) establish(hold uint16) {
	r.t.Helper()
	r.read()
	r.send(open(asn, hold, "10.0.0.1", bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC), bgp.NewCapFourOctetASNumber(asn)))
	r.read()
	r.send(bgp.NewBGPKeepAliveMessage())
}

func TestSessionErrors(t *testing.T) {
	rec := &testbgp.Recorder{}
	s := start(t, rec, neighbor(t, "127.0.0.0/24"))

	t.Run("unconfigured address is dropped", func(t *testing.T) {
		r := dial(t, s, "127.0.9.9")
		_, err := r.c.Read(make([]byte, 1))
		assert.Error(t, err)
	})
	t.Run("hold timer", func(t *testing.T) {
		r := dial(t, s, "127.0.0.41")
		r.establish(3)
		assert.Equal(t, uint8(bgp.BGP_ERROR_HOLD_TIMER_EXPIRED), r.notification().ErrorCode)
	})
	t.Run("collision keeps the established session", func(t *testing.T) {
		before := len(rec.Ups())
		a := dial(t, s, "127.0.0.42")
		a.establish(90)
		testbgp.Eventually(t, "up", func() bool { return len(rec.Ups()) > before })
		b := dial(t, s, "127.0.0.42")
		assert.Equal(t, uint8(bgp.BGP_ERROR_CEASE), b.notification().ErrorCode)
	})
	t.Run("malformed framing resets", func(t *testing.T) {
		r := dial(t, s, "127.0.0.43")
		r.establish(90)
		msg := make([]byte, 23)
		for i := range 16 {
			msg[i] = 0xff
		}
		msg[17], msg[18], msg[19] = 23, bgp.BGP_MSG_UPDATE, 0xff
		_, err := r.c.Write(msg)
		require.NoError(t, err)
		assert.Equal(t, uint8(bgp.BGP_ERROR_UPDATE_MESSAGE_ERROR), r.notification().ErrorCode)
	})
	t.Run("oversized message", func(t *testing.T) {
		r := dial(t, s, "127.0.0.44")
		r.establish(90)
		msg := make([]byte, bgp.BGP_HEADER_LENGTH)
		for i := range 16 {
			msg[i] = 0xff
		}
		msg[16], msg[17], msg[18] = 0xff, 0xff, bgp.BGP_MSG_UPDATE
		_, err := r.c.Write(msg)
		require.NoError(t, err)
		assert.Equal(t, uint8(bgp.BGP_ERROR_MESSAGE_HEADER_ERROR), r.notification().ErrorCode)
	})
	t.Run("peer notification", func(t *testing.T) {
		r := dial(t, s, "127.0.0.45")
		r.establish(90)
		r.send(bgp.NewBGPNotificationMessage(bgp.BGP_ERROR_CEASE, bgp.BGP_ERROR_SUB_ADMINISTRATIVE_SHUTDOWN, []byte("\x03bye")))
		// The reasons of the sessions above can still arrive.
		testbgp.Eventually(t, "down because of the notification", func() bool {
			return slices.Contains(rec.Reasons(), `peer sent a notification: administrative shutdown, "bye" (code 6/2)`)
		})
	})
	t.Run("second open", func(t *testing.T) {
		r := dial(t, s, "127.0.0.46")
		r.establish(90)
		r.send(open(asn, 90, "10.0.0.1"))
		assert.Equal(t, uint8(bgp.BGP_ERROR_FSM_ERROR), r.notification().ErrorCode)
	})
}

// TestNeverSendsUpdates is the safety property the collector promises.
func TestNeverSendsUpdates(t *testing.T) {
	rec := &testbgp.Recorder{}
	s := start(t, rec, neighbor(t, "127.0.0.0/24"))
	p := testbgp.Start(t, testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.7", LocalAddress: "127.0.0.50",
		Collector: s.Addrs()[0], Families: []bgp.Family{bgp.RF_IPv4_UC}})
	r := dial(t, s, "127.0.0.51")
	r.establish(3)
	p.Announce(bgp.RF_IPv4_UC, testbgp.Must(bgp.NewIPAddrPrefix(netip.MustParsePrefix("203.0.113.0/24"))), "10.255.0.1", testbgp.Path()...)
	r.send(bgp.NewBGPRouteRefreshMessage(1, 0, 1))
	for range 3 {
		m := r.read()
		if m.Header.Type == bgp.BGP_MSG_NOTIFICATION {
			break
		}
		assert.Equal(t, uint8(bgp.BGP_MSG_KEEPALIVE), m.Header.Type)
	}
}

func TestConnectOutWithMD5AndGTSM(t *testing.T) {
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.60:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	rec := &testbgp.Recorder{}
	n := neighbor(t, "127.0.0.60/32")
	n.Connect, n.TTLSecurity = true, 1
	n.Port = uint16(l.Addr().(*net.TCPAddr).Port)
	start(t, rec, n)
	c, err := l.Accept()
	require.NoError(t, err)
	raw{t, c}.read()
	require.NoError(t, c.Close())
}

func TestValidate(t *testing.T) {
	good := neighbor(t, "10.0.0.1/32")
	id := netip.MustParseAddr("10.0.0.254")
	mod := func(f func(*speaker.Neighbor)) []speaker.Neighbor {
		n := good
		f(&n)
		return []speaker.Neighbor{n}
	}
	bad := map[string]speaker.Config{
		"router id": {ASN: 1, RouterID: netip.MustParseAddr("::1")},
		"asn":       {RouterID: id},
		"duplicate": {ASN: 1, RouterID: id, Neighbors: []speaker.Neighbor{good, good}},
		"address":   {ASN: 1, RouterID: id, Neighbors: mod(func(n *speaker.Neighbor) { n.Prefix = netip.Prefix{} })},
		"dial range": {ASN: 1, RouterID: id, Neighbors: mod(func(n *speaker.Neighbor) {
			n.Prefix, n.Connect = netip.MustParsePrefix("10.0.0.0/24"), true
		})},
		"password":  {ASN: 1, RouterID: id, Neighbors: mod(func(n *speaker.Neighbor) { n.Password = string(make([]byte, 81)) })},
		"hold time": {ASN: 1, RouterID: id, Neighbors: mod(func(n *speaker.Neighbor) { n.HoldTime = time.Second })},
		"families":  {ASN: 1, RouterID: id, Neighbors: mod(func(n *speaker.Neighbor) { n.Families = nil })},
	}
	for name, c := range bad {
		assert.Error(t, c.Validate(), name)
	}
}

// TestHandshakeInterrupted covers peers that misbehave between OPEN and the
// first KEEPALIVE. None may count as established.
func TestHandshakeInterrupted(t *testing.T) {
	rec := &testbgp.Recorder{}
	n := neighbor(t, "127.0.0.0/24")
	n.HoldTime = 30 * time.Second
	s := start(t, rec, n)

	r := dial(t, s, "127.0.0.50")
	o, ok := r.read().Body.(*bgp.BGPOpen)
	require.True(t, ok)
	assert.Equal(t, uint16(30), o.HoldTime)
	r.send(open(asn, 90, "10.0.0.1", bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC), bgp.NewCapFourOctetASNumber(asn)))
	r.read()
	r.send(open(asn, 90, "10.0.0.1", bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC))) // A second OPEN.
	got := r.notification()
	assert.Equal(t, uint8(bgp.BGP_ERROR_FSM_ERROR), got.ErrorCode)
	assert.Equal(t, uint8(2), got.ErrorSubcode)

	r = dial(t, s, "127.0.0.51")
	r.read()
	r.send(bgp.NewBGPNotificationMessage(bgp.BGP_ERROR_CEASE, 2, nil))

	r = dial(t, s, "127.0.0.52")
	r.read()
	_, err := r.c.Write(make([]byte, bgp.BGP_HEADER_LENGTH)) // No marker.
	require.NoError(t, err)
	assert.Equal(t, uint8(bgp.BGP_ERROR_MESSAGE_HEADER_ERROR), r.notification().ErrorCode)

	r = dial(t, s, "127.0.0.53")
	r.read()
	require.NoError(t, r.c.Close())
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, rec.Ups())
}

// slowly takes its time to log that a router is refused for a while.
type slowly struct{ slog.Handler }

func (h slowly) WithAttrs(as []slog.Attr) slog.Handler { return slowly{h.Handler.WithAttrs(as)} }

func (slowly) Handle(_ context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "router keeps resetting") {
		time.Sleep(300 * time.Millisecond)
	}
	return nil
}

// Each reset makes a router send its whole table again. Once it is refused for
// that, its last session is gone and cannot be in the way of the next.
func TestRouterThatKeepsResetting(t *testing.T) {
	rec := &testbgp.Recorder{}
	s := startLogging(t, rec, slog.New(slowly{quiet.Handler()}), neighbor(t, "127.0.0.40/32"))
	for i := range 4 {
		var r raw
		testbgp.Eventually(t, "the last session is gone", func() bool { return len(rec.Reasons()) == i })
		r = dial(t, s, "127.0.0.40")
		r.send(open(asn, 90, "10.0.0.40", bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC)))
		r.send(bgp.NewBGPKeepAliveMessage())
		testbgp.Eventually(t, "session up", func() bool { return len(rec.Ups()) == i+1 })
		require.NoError(t, r.c.Close())
	}
	testbgp.Eventually(t, "the last one ends", func() bool { return len(rec.Reasons()) == 4 })
	testbgp.Eventually(t, "it is refused", func() bool {
		n, ok := dial(t, s, "127.0.0.40").read().Body.(*bgp.BGPNotification)
		return ok && n.ErrorSubcode == bgp.BGP_ERROR_SUB_CONNECTION_REJECTED
	})
	n := neighbor(t, "127.0.0.40/32")
	require.NoError(t, s.Reload([]speaker.Neighbor{n}))
	_, ok := dial(t, s, "127.0.0.40").read().Body.(*bgp.BGPOpen)
	assert.True(t, ok, "an operator's change gives it another chance")
}

type fragile struct{ testbgp.Recorder }

func (*fragile) EndOfRib(*pb.Peer, string) { panic("a bug") }

func TestAFaultCostsOneSession(t *testing.T) {
	rec := &fragile{}
	cfg := speaker.Config{ASN: asn, RouterID: netip.MustParseAddr("10.0.0.254"), Listen: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:0")},
		Neighbors: []speaker.Neighbor{neighbor(t, "127.0.0.41/32"), neighbor(t, "127.0.0.42/32")}}
	s := speaker.New(cfg, rec, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, s.Listen(ctx))
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	up := func(src string) raw {
		r := dial(t, s, src)
		r.send(open(asn, 90, "10.0.0.41", bgp.NewCapMultiProtocol(bgp.RF_IPv4_UC)))
		r.send(bgp.NewBGPKeepAliveMessage())
		return r
	}
	up("127.0.0.42")
	bad := up("127.0.0.41")
	testbgp.Eventually(t, "both up", func() bool { return len(rec.Ups()) == 2 })
	bad.send(bgp.NewBGPUpdateMessage(nil, nil, nil))
	testbgp.Eventually(t, "one ends", func() bool { return len(rec.Reasons()) == 1 })
	assert.Contains(t, rec.Reasons()[0], "internal error")
	assert.Equal(t, speaker.Gone, rec.Ends()[0], "nobody knows whether all of its changes went out")
}

// A reload, which every new connection to the server brings, must not make the
// collector call routers that it already talks to.
func TestNoCallsWhileConnected(t *testing.T) {
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.61:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	var calls atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			calls.Add(1)
			_ = c.Close()
		}
	}()
	rec := &testbgp.Recorder{}
	n := neighbor(t, "127.0.0.61/32")
	s := start(t, rec, n)
	testbgp.Start(t, testbgp.Options{ASN: asn, CollectorASN: asn, RouterID: "10.255.0.61", LocalAddress: "127.0.0.61",
		Collector: s.Addrs()[0], Families: []bgp.Family{bgp.RF_IPv4_UC}})
	testbgp.Eventually(t, "session", func() bool { return len(rec.Ups()) == 1 })
	n.Connect, n.Port = true, uint16(l.Addr().(*net.TCPAddr).Port)
	require.NoError(t, s.Reload([]speaker.Neighbor{n})) // Changed, so that session ends.
	testbgp.Eventually(t, "session again", func() bool { return len(rec.Ups()) == 2 })
	before := calls.Load()
	for range 5 {
		n.Location += "x"
		require.NoError(t, s.Reload([]speaker.Neighbor{n}))
		time.Sleep(time.Second)
	}
	assert.LessOrEqual(t, calls.Load()-before, int32(1), "one may have been under way")
	assert.Len(t, rec.Reasons(), 1)
}

// TestSecondAddressTaken fails halfway, with a password that the first socket
// had already got, and tries again.
func TestSecondAddressTaken(t *testing.T) {
	lc := net.ListenConfig{}
	taken, err := lc.Listen(t.Context(), "tcp4", "127.0.0.2:0")
	require.NoError(t, err)
	n := neighbor(t, "127.0.0.43/32")
	n.Password = "secret"
	port := taken.Addr().(*net.TCPAddr).AddrPort().Port()
	s := speaker.New(speaker.Config{ASN: asn, RouterID: netip.MustParseAddr("10.0.0.254"), Neighbors: []speaker.Neighbor{n},
		Listen: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:0"), netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), port)}}, &testbgp.Recorder{}, quiet)
	require.Error(t, s.Listen(t.Context()))
	require.NoError(t, s.Reload([]speaker.Neighbor{n, neighbor(t, "127.0.0.44/32")}), "neighbors can change meanwhile")
	require.NoError(t, taken.Close())
	require.NoError(t, s.Listen(t.Context()))
	assert.Len(t, s.Addrs(), 2)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, s.Serve(ctx))
}
