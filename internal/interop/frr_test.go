//go:build interop

package interop_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/bmp"
	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

const image = "quay.io/frrouting/frr:10.4.1"

// The container has its own network namespace, so none of this reaches the host.
const links = `set -e
ip link add RED type vrf table 100; ip link set RED up
ip link add red0 type dummy; ip link set red0 master RED; ip addr add 10.1.0.1/24 dev red0; ip addr add 2001:db8:a::1/64 dev red0; ip link set red0 up
ip addr add 10.255.0.1/32 dev lo
ip link add br10 type bridge; ip link set br10 up
ip link add vx10 type vxlan id 10010 local 10.255.0.1 dstport 4789 nolearning; ip link set vx10 master br10; ip link set vx10 up
ip link add h1 type dummy; ip link set h1 master br10; ip link set h1 up
bridge fdb add 00:50:56:aa:bb:01 dev h1 master static
ip link add br50 type bridge; ip link set br50 master RED; ip link set br50 up
ip link add vx50 type vxlan id 50001 local 10.255.0.1 dstport 4789 nolearning; ip link set vx50 master br50; ip link set vx50 up
ip link add AS1050 type vrf table 1050; ip link set AS1050 up
ip link add lite type dummy; ip link set lite master AS1050; ip addr add 10.5.0.1/24 dev lite; ip link set lite up
`

const config = `frr defaults traditional
hostname frr1
log file /tmp/frr.log debugging
debug bgp neighbor-events
debug bgp keepalives
vrf RED
 vni 50001
exit-vrf
router bgp 65000
 bgp router-id 10.255.0.1
 no bgp ebgp-requires-policy
 no bgp default ipv4-unicast
 no bgp network import-check
 neighbor GATEWAY remote-as 65000
 neighbor GATEWAY password interop-secret
 neighbor GATEWAY passive
 neighbor GATEWAY capability extended-nexthop
 neighbor GATEWAY description Route collector
 address-family ipv4 unicast
  network 203.0.113.0/24
  network 198.51.100.0/24 route-map MARK
  neighbor GATEWAY activate
 exit-address-family
 address-family ipv6 unicast
  network 2001:db8:1::/48
  neighbor GATEWAY activate
 exit-address-family
 address-family ipv4 vpn
  neighbor GATEWAY activate
 exit-address-family
 address-family ipv6 vpn
  neighbor GATEWAY activate
 exit-address-family
 address-family l2vpn evpn
  neighbor GATEWAY activate
  advertise-all-vni
 exit-address-family
 bmp targets explorer
  bmp monitor ipv4 unicast loc-rib
  bmp monitor ipv6 unicast loc-rib
  bmp monitor ipv4 unicast pre-policy
  bmp stats interval 1000
  bmp import-vrf-view AS1050
  bmp connect BMPHOST port BMPPORT min-retry 100 max-retry 500
 exit
exit
router bgp 65000 vrf RED
 bgp router-id 10.255.0.1
 no bgp network import-check
 address-family ipv4 unicast
  redistribute connected
  label vpn export 5001
  rd vpn export 10.255.0.1:100
  rt vpn both 65000:100
  export vpn
  import vpn
 exit-address-family
 address-family ipv6 unicast
  redistribute connected
  label vpn export 5002
  rd vpn export 10.255.0.1:100
  rt vpn both 65000:100
  export vpn
  import vpn
 exit-address-family
 address-family l2vpn evpn
  rd 10.255.0.1:50
  advertise ipv4 unicast
  advertise ipv6 unicast
 exit-address-family
exit
router bgp 65000 vrf AS1050
 bgp router-id 10.5.0.1
 no bgp network import-check
 address-family ipv4 unicast
  network 1.1.1.0/24
 exit-address-family
exit
route-map MARK permit 10
 set community 65000:42 no-export
 set large-community 65000:1:2
 set metric 77
exit
`

func docker(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "docker", args...)
	var said strings.Builder // Apart from the answer: it has the progress when an image is not there yet.
	cmd.Stderr = &said
	out, err := cmd.Output()
	require.NoError(t, err, "docker %s: %s%s", args[0], out, &said)
	return strings.TrimSpace(string(out))
}

// frr starts a router that connects to a station and to a speaker, which tell
// all they hear to h. It returns the container and its two addresses, of the
// router and of this side.
func frr(t *testing.T, h speaker.Handler) (id string, router netip.Addr, here string) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(logs(t), nil))
	// FRR refuses an IPv6 family on a link without an IPv6 address.
	network := "bgpx-interop-" + strconv.Itoa(os.Getpid())
	docker(t, "network", "create", "--ipv6", network)
	t.Cleanup(func() {
		_ = exec.CommandContext(context.WithoutCancel(t.Context()), "docker", "network", "rm", network).Run()
	})
	id = docker(t, "run", "-d", "--rm", "--init", "--network", network, "--cap-add", "NET_ADMIN", "--cap-add", "SYS_ADMIN", "--sysctl", "net.ipv6.conf.all.disable_ipv6=0",
		"--entrypoint", "sleep", image, "600")
	t.Cleanup(func() { _ = exec.CommandContext(context.WithoutCancel(t.Context()), "docker", "rm", "-f", id).Run() })
	addr := netip.MustParseAddr(docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id))
	gw := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}", id)
	addr6 := netip.MustParseAddr(docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.GlobalIPv6Address}}{{end}}", id))
	gw6 := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPv6Gateway}}{{end}}", id)

	ctx, cancel := context.WithCancel(t.Context())
	station := bmp.New([]bmp.Router{{Name: "frr1", Prefix: netip.PrefixFrom(addr, 32)}}, h, quiet)
	require.NoError(t, station.Listen(ctx, gw+":0"))
	stationDone := make(chan struct{})
	go func() { defer close(stationDone); _ = station.Serve(ctx) }()

	dir := t.TempDir()
	conf := strings.NewReplacer("GATEWAY", gw6, "BMPHOST", gw, "BMPPORT", station.Addrs()[0].String()[strings.LastIndex(station.Addrs()[0].String(), ":")+1:]).Replace(config)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "frr.conf"), []byte(conf), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "links.sh"), []byte(links), 0o644))
	docker(t, "cp", dir+"/.", id+":/tmp/")
	docker(t, "exec", id, "sh", "/tmp/links.sh")
	docker(t, "exec", id, "sh", "-c", `cp /tmp/frr.conf /etc/frr/frr.conf && chown frr:frr /etc/frr/frr.conf &&
		sed -i -e 's/^bgpd=no/bgpd=yes/' -e 's/^bgpd_options=.*/bgpd_options="-A 127.0.0.1 -M bmp"/' /etc/frr/daemons && /usr/lib/frr/frrinit.sh start`)

	var fams []bgp.Family
	for _, n := range bgpdecode.AllFamilies() {
		f, err := bgpdecode.ParseFamily(n)
		require.NoError(t, err)
		fams = append(fams, f)
	}
	s := speaker.New(speaker.Config{ASN: 65000, RouterID: netip.MustParseAddr("10.255.0.250"), Neighbors: []speaker.Neighbor{{
		Name: "frr1", Prefix: netip.PrefixFrom(addr6, 128), ASN: 65000, Password: "interop-secret", Families: fams, Connect: true, Port: 179}}}, h, quiet)
	require.NoError(t, s.Listen(ctx))
	speakerDone := make(chan struct{})
	go func() { defer close(speakerDone); _ = s.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-stationDone; <-speakerDone })
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.CommandContext(context.WithoutCancel(t.Context()), "docker", "exec", id, "vtysh", "-c", "show bgp summary",
				"-c", "show bgp all", "-c", "show bmp", "-c", "show evpn vni", "-c", "show running-config").CombinedOutput()
			t.Logf("router state: %s", out)
		}
	})
	return id, addr6, gw6
}

func TestFRR(t *testing.T) {
	rec := &testbgp.Recorder{}
	id, addr6, gw6 := frr(t, rec)

	find := func(source, family, nlri string) *testbgp.Recorded {
		for _, r := range rec.All() {
			if r.Peer.GetSource() == source && r.Route.GetFamily() == family && strings.HasPrefix(r.Route.GetNlri(), nlri) && !r.Route.GetWithdrawn() {
				return &r
			}
		}
		return nil
	}
	want := []struct{ source, family, nlri string }{
		{"bgp", "ipv4-unicast", "203.0.113.0/24"},
		{"bgp", "ipv6-unicast", "2001:db8:1::/48"},
		{"bgp", "vpnv4", "10.1.0.0/24"},
		{"bgp", "vpnv6", "2001:db8:a::/64"},
		{"bgp", "l2vpn-evpn", "[2]:[0]:[48]:[00:50:56:aa:bb:01]"},
		{"bgp", "l2vpn-evpn", "[3]:"},
		{"bgp", "l2vpn-evpn", "[5]:[0]:[24]:[10.1.0.0]"},
		{"bmp", "ipv4-unicast", "203.0.113.0/24"},
		{"bmp", "ipv6-unicast", "2001:db8:1::/48"},
	}
	for _, w := range want {
		testbgp.Eventually(t, w.source+" "+w.family+" "+w.nlri, func() bool { return find(w.source, w.family, w.nlri) != nil })
	}

	// An IPv4 route over an IPv6 next hop. The router sends it only to who
	// understands it (RFC 8950), and FRRouting only in sessions over IPv6.
	assert.Equal(t, addr6.String(), find("bgp", "ipv4-unicast", "203.0.113.0/24").Attrs.GetNextHop())

	marked := find("bgp", "ipv4-unicast", "198.51.100.0/24")
	require.NotNil(t, marked)
	assert.ElementsMatch(t, []string{"65000:42", "no-export"}, marked.Attrs.GetCommunities())
	assert.Equal(t, []string{"65000:1:2"}, marked.Attrs.GetLargeCommunities())
	assert.EqualValues(t, 77, marked.Attrs.GetMed())

	vpn := find("bgp", "vpnv4", "10.1.0.0/24")
	assert.Equal(t, "10.255.0.1:100", vpn.Route.GetRd())
	assert.Equal(t, []uint32{5001}, vpn.Route.GetLabels())
	assert.Contains(t, vpn.Attrs.GetRouteTargets(), "65000:100")

	mac := find("bgp", "l2vpn-evpn", "[2]:")
	assert.Equal(t, uint32(10010), mac.Route.GetLabels()[0])
	assert.Equal(t, "vxlan", mac.Attrs.GetEncapsulation())
	assert.Contains(t, mac.Attrs.GetRouteTargets(), "65000:10010")

	assert.Equal(t, "loc-rib", find("bmp", "ipv4-unicast", "203.0.113.0/24").Peer.GetRib())

	// A VRF without a distinguisher or route targets has a number that FRRouting
	// made up, and its name.
	testbgp.Eventually(t, "route of a plain VRF", func() bool { return find("bmp", "ipv4-unicast", "1.1.1.0/24") != nil })
	lite := find("bmp", "ipv4-unicast", "1.1.1.0/24")
	assert.Regexp(t, `^0:\d+$`, lite.Peer.GetDistinguisher())
	assert.Equal(t, "AS1050", lite.Peer.GetVrfName())

	// What FRRouting says about itself, its neighbors and their tables.
	testbgp.Eventually(t, "statistics", func() bool {
		return slices.ContainsFunc(rec.Counted(), func(c testbgp.Counted) bool { return c.Peer.GetAddress() == gw6 })
	})
	for _, c := range rec.Counted() {
		t.Logf("counted: %s %s %v", c.Peer.GetAddress(), c.Peer.GetRib(), c.Counts)
		assert.Contains(t, c.Peer.GetSoftware(), "FRRouting")
		if c.Peer.GetAddress() == gw6 {
			assert.Equal(t, "Route collector", c.Peer.GetDescription())
		}
	}

	docker(t, "exec", id, "vtysh", "-c", "configure terminal", "-c", "router bgp 65000", "-c", "address-family ipv4 unicast", "-c", "no network 203.0.113.0/24")
	testbgp.Eventually(t, "withdrawal", func() bool { _, ok := rec.Find("ipv4-unicast", "", "203.0.113.0/24", true); return ok })
}

// sink collects what a collector would send.
type sink struct {
	mu       sync.Mutex
	routes   int
	controls []*pb.Control
}

func (s *sink) Put(b *pb.Batch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes += len(b.GetRoutes())
	s.controls = append(s.controls, b.GetControls()...)
	return nil
}

func (*sink) Pending() int { return 0 }

func (*sink) Took() time.Duration { return 0 }

func (s *sink) read(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// However FRRouting ends, what it sends when it is back is not news.
func TestFRRComesBack(t *testing.T) {
	out := &sink{}
	p := collector.NewPipeline(out, 1, 1000, collector.NewMetrics(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.Hold(time.Minute)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { p.Run(stop); close(done) }()
	t.Cleanup(func() { close(stop); <-done })
	id, _, _ := frr(t, p)

	// quiet waits until nothing has come for some seconds, and until there are as
	// many complete BGP sessions as said.
	sessions := 0
	quiet := func(what string) (routes int) {
		t.Helper()
		sessions++
		last, since := -1, time.Now()
		require.Eventually(t, func() bool { // The time between attempts grows.
			up, complete := map[uint64]bool{}, map[uint64]int{}
			out.read(func() {
				for _, c := range out.controls {
					if x := c.GetPeerUp().GetPeer(); x.GetSource() == "bgp" {
						up[x.GetSessionId()] = true
					}
					if x := c.GetEndOfRib().GetPeer(); x.GetSource() == "bgp" {
						complete[x.GetSessionId()]++
					}
				}
				routes = out.routes
			})
			if routes != last || len(up) != sessions || len(complete) != sessions {
				last, since = routes, time.Now()
			}
			return routes > 0 && time.Since(since) > 5*time.Second
		}, time.Minute, 50*time.Millisecond, what)
		return routes
	}
	before := quiet("the first table")
	start := "/usr/lib/frr/frrinit.sh start"
	for what, how := range map[string]string{
		"killed":    "kill -9 $(pidof bgpd)", // watchfrr starts it again.
		"stopped":   "/usr/lib/frr/frrinit.sh stop; sleep 1; " + start,
		"restarted": "/usr/lib/frr/frrinit.sh restart",
	} {
		_ = exec.CommandContext(t.Context(), "docker", "exec", id, "sh", "-c", how).Run()
		after := quiet(what)
		t.Logf("%s: %d routes after the %d so far", what, after-before, before)
		assert.Equal(t, before, after, what)
		before = after
	}
	out.read(func() {
		for _, c := range out.controls {
			if d := c.GetPeerDown(); d.GetPeer().GetSource() == "bgp" {
				assert.True(t, d.GetKept(), d.GetReason())
			}
			assert.Nil(t, c.GetTableLost())
			assert.Nil(t, c.GetMissing())
		}
	})
}

type testLog struct{ t *testing.T }

func (l testLog) Write(b []byte) (int, error) {
	l.t.Log(strings.TrimSpace(string(b)))
	return len(b), nil
}

func logs(t *testing.T) io.Writer { t.Helper(); return testLog{t} }
