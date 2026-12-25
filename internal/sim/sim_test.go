package sim_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/bmp"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/sim"
	"github.com/jvoss/bgpexplorer/internal/speaker"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func stations(t *testing.T, rec *testbgp.Recorder) (bgpAddr, bmpAddr string) {
	t.Helper()
	var fams []bgp.Family
	for _, n := range bgpdecode.AllFamilies() {
		f, err := bgpdecode.ParseFamily(n)
		require.NoError(t, err)
		fams = append(fams, f)
	}
	loop := netip.MustParsePrefix("127.0.0.0/8")
	s := speaker.New(speaker.Config{ASN: sim.ASN, RouterID: netip.MustParseAddr("10.255.0.250"), Listen: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:0")},
		Neighbors: []speaker.Neighbor{{Prefix: loop, ASN: sim.ASN, Families: fams}}}, rec, quiet)
	require.NoError(t, s.Listen(t.Context()))
	m := bmp.New([]bmp.Router{{Prefix: loop}}, rec, quiet)
	require.NoError(t, m.Listen(t.Context(), "127.0.0.1:0"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 2)
	go func() { _ = s.Serve(ctx); done <- struct{}{} }()
	go func() { _ = m.Serve(ctx); done <- struct{}{} }()
	t.Cleanup(func() { cancel(); <-done; <-done })
	return s.Addrs()[0].String(), m.Addrs()[0].String()
}

func TestNetworkTalksRealProtocols(t *testing.T) {
	rec := &testbgp.Recorder{}
	b, m := stations(t, rec)
	n := sim.NewNetwork(sim.Config{BGP: b, BMP: m, Prefixes: 500, Churn: 200, Settle: time.Second, Incidents: time.Millisecond, Speed: 200, Log: quiet})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	testbgp.Eventually(t, "all sessions", func() bool { return len(rec.Ups()) >= 7+5 })
	seen := func(f func(*pb.Route) bool) bool {
		for _, r := range rec.All() {
			if f(r.Route) {
				return true
			}
		}
		return false
	}
	for _, fam := range []string{"ipv4-unicast", "ipv6-unicast", "vpnv4", "vpnv6", "l2vpn-evpn"} {
		testbgp.Eventually(t, fam, func() bool { return seen(func(r *pb.Route) bool { return r.GetFamily() == fam }) })
	}
	hijacked := func() bool {
		for _, r := range rec.All() {
			if strings.HasSuffix(r.Attrs.GetAsPath(), " 455666") {
				return true
			}
		}
		return false
	}
	testbgp.Eventually(t, "a staged hijack", hijacked)
	testbgp.Eventually(t, "a withdrawal", func() bool { return seen(func(r *pb.Route) bool { return r.GetWithdrawn() }) })
	testbgp.Eventually(t, "the MAC moves", func() bool {
		return seen(func(r *pb.Route) bool {
			return strings.Contains(r.GetNlri(), "00:50:56:10:00:01") && r.GetRd() == "10.255.1.3:10010"
		})
	})
	testbgp.Eventually(t, "the core router restarts", func() bool { return len(rec.Reasons()) > 0 })
	cancel()
	<-done
}

func TestInternetIsConsistent(t *testing.T) {
	w := sim.NewInternet(3000)
	require.Equal(t, 3000, w.Len())
	seen := map[string]bool{}
	carried := 0
	sel := w.Selected(4)
	for k := range sel.Keys() {
		r := sel.Get(k)[0]
		assert.False(t, seen[r.NLRI.String()], r.NLRI.String())
		seen[r.NLRI.String()] = true
		if r.Attrs != nil {
			carried++
		}
	}
	assert.Greater(t, carried, 2900)

	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(w.WriteROAs(pw)) }()
	v := &rpki.Validator{}
	require.NoError(t, v.Load(pr))
	st, _ := v.Validate(netip.MustParsePrefix("8.8.8.0/24"), 15169)
	assert.Equal(t, rpki.Valid, st)
}

func TestLoad(t *testing.T) {
	rec := &testbgp.Recorder{}
	b, _ := stations(t, rec)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sim.Load(ctx, b, 2, 1001, quiet); close(done) }()
	testbgp.Eventually(t, "both tables", func() bool { return len(rec.All()) == 2002 })
	cancel()
	<-done
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	sim.Load(ctx, "127.0.0.1:1", 1, 1, quiet)
}

func TestCatalog(t *testing.T) {
	b, err := json.Marshal(sim.Catalog())
	require.NoError(t, err)
	assert.Contains(t, string(b), "64500:1001")
	assert.NotContains(t, string(b), "7777")
}

func TestFleetOfRedundantRouters(t *testing.T) {
	a, b := &testbgp.Recorder{}, &testbgp.Recorder{}
	first, _ := stations(t, a)
	second, _ := stations(t, b)
	n := sim.NewNetwork(sim.Config{BGP: first, Second: second, Prefixes: 20, Fleet: 45, VPNs: 20, Log: quiet})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	testbgp.Eventually(t, "the fleet", func() bool { return len(a.Ups()) == 7+45 })
	testbgp.Eventually(t, "the redundant sessions", func() bool { return len(b.Ups()) == 7 })
	testbgp.Eventually(t, "a customer route", func() bool {
		for _, r := range b.All() {
			if strings.Contains(strings.Join(r.Attrs.GetRouteTargets(), " "), "64500:100019") {
				return true
			}
		}
		return false
	})
	cancel()
	<-done
	vs := sim.Customers(1000)
	names := map[string]bool{}
	for i := range vs {
		names[vs[i].Name] = true
	}
	assert.Len(t, names, 1000)
}
