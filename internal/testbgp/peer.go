package testbgp

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/api"
	"github.com/osrg/gobgp/v4/pkg/apiutil"
	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/osrg/gobgp/v4/pkg/server"
	"github.com/stretchr/testify/require"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

// Peer is a real GoBGP daemon running in the test process.
type Peer struct {
	*server.BgpServer
	t *testing.T
}

// Options configure a GoBGP peer.
type Options struct {
	ASN, CollectorASN uint32
	RouterID          string
	LocalAddress      string // Source address; each peer needs its own.
	Collector         net.Addr
	Families          []bgp.Family
	Password          string
	AddPath           bool
	ListenPort        int  // Zero does not listen.
	NoEndOfRIB        bool // As some routers do.
}

// Start runs a daemon that dials the collector.
func Start(t *testing.T, o Options) *Peer {
	t.Helper()
	s := server.NewBgpServer(server.LoggerOption(slog.New(slog.NewTextHandler(io.Discard, nil)), nil))
	go s.Serve()
	ctx := context.Background()
	global := &api.Global{Asn: o.ASN, RouterId: o.RouterID, ListenPort: -1}
	if o.ListenPort != 0 {
		global.ListenPort, global.ListenAddresses = int32(o.ListenPort), []string{"127.0.0.1"}
	}
	require.NoError(t, s.StartBgp(ctx, &api.StartBgpRequest{Global: global}))
	t.Cleanup(func() { _ = s.StopBgp(context.Background(), &api.StopBgpRequest{}) })
	p := &Peer{BgpServer: s, t: t}
	if o.Collector != nil {
		p.Connect(o)
	}
	return p
}

// Connect adds the collector as a neighbor.
func (p *Peer) Connect(o Options) {
	p.t.Helper()
	col, ok := o.Collector.(*net.TCPAddr)
	require.True(p.t, ok)
	var afs []*api.AfiSafi
	for _, f := range o.Families {
		af := &api.AfiSafi{Config: &api.AfiSafiConfig{Enabled: true,
			Family: &api.Family{Afi: api.Family_Afi(f.Afi()), Safi: api.Family_Safi(f.Safi())}}}
		af.MpGracefulRestart = &api.MpGracefulRestart{Config: &api.MpGracefulRestartConfig{Enabled: !o.NoEndOfRIB}}
		if o.AddPath {
			af.AddPaths = &api.AddPaths{Config: &api.AddPathsConfig{SendMax: 8}}
		}
		afs = append(afs, af)
	}
	// GoBGP sends End-of-RIB only with graceful restart.
	restart := &api.GracefulRestart{Enabled: true, RestartTime: 1}
	if o.NoEndOfRIB {
		restart = nil
	}
	require.NoError(p.t, p.AddPeer(context.Background(), &api.AddPeerRequest{Peer: &api.Peer{
		Conf:      &api.PeerConf{NeighborAddress: col.IP.String(), PeerAsn: o.CollectorASN, LocalAsn: o.ASN, AuthPassword: o.Password},
		Transport: &api.Transport{LocalAddress: o.LocalAddress, RemotePort: uint32(col.Port)},
		Timers:    &api.Timers{Config: &api.TimersConfig{ConnectRetry: 1, HoldTime: 9, KeepaliveInterval: 3, IdleHoldTimeAfterReset: 1}},
		AfiSafis:  afs, GracefulRestart: restart,
	}}))
}

// Announce originates a route.
func (p *Peer) Announce(f bgp.Family, n bgp.NLRI, nextHop string, attrs ...bgp.PathAttributeInterface) {
	p.t.Helper()
	nh := netip.MustParseAddr(nextHop)
	all := append([]bgp.PathAttributeInterface{}, attrs...)
	if f == bgp.RF_IPv4_UC {
		all = append(all, Must(bgp.NewPathAttributeNextHop(nh)))
	} else {
		all = append(all, Must(bgp.NewPathAttributeMpReachNLRI(f, []bgp.PathNLRI{{NLRI: n}}, nh)))
	}
	resp, err := p.AddPath(apiutil.AddPathRequest{Paths: []*apiutil.Path{{Family: f, Nlri: n, Attrs: all}}})
	require.NoError(p.t, err)
	for _, r := range resp {
		require.NoError(p.t, r.Error)
	}
}

// Withdraw removes a route.
func (p *Peer) Withdraw(f bgp.Family, n bgp.NLRI) {
	p.t.Helper()
	require.NoError(p.t, p.DeletePath(apiutil.DeletePathRequest{Paths: []*apiutil.Path{{
		Family: f, Nlri: n, Withdrawal: true,
		Attrs: []bgp.PathAttributeInterface{
			bgp.NewPathAttributeOrigin(0),
			Must(bgp.NewPathAttributeMpReachNLRI(f, []bgp.PathNLRI{{NLRI: n}}, netip.MustParseAddr("10.255.0.1"))),
		},
	}}}))
}

// Recorded is a route with the attributes it arrived with.
type Recorded struct {
	Peer  *pb.Peer
	Route *pb.Route
	Attrs *pb.Attributes
}

// Recorder is a speaker.Handler that remembers what it receives.
type Recorder struct {
	mu    sync.Mutex
	Limit int
	Err   error

	ups, downs []*pb.Peer
	reasons    []string
	ends       []speaker.End
	routes     []Recorded
	eors       []string
	counts     []Counted
}

// Counted is what a router counted for one of its tables.
type Counted struct {
	Peer   *pb.Peer
	Counts []*pb.RouterCount
}

// PeerUp implements speaker.Handler.
func (r *Recorder) PeerUp(p *pb.Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ups = append(r.ups, p)
}

// PeerDown implements speaker.Handler.
func (r *Recorder) PeerDown(p *pb.Peer, reason string, end speaker.End) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.downs = append(r.downs, p)
	r.reasons = append(r.reasons, reason)
	r.ends = append(r.ends, end)
}

// Update implements speaker.Handler.
func (r *Recorder) Update(p *pb.Peer, a *pb.Attributes, routes []*pb.Route) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rt := range routes {
		r.routes = append(r.routes, Recorded{p, rt, a})
	}
	if r.Limit > 0 && len(r.routes) > r.Limit {
		return r.Err
	}
	return nil
}

// EndOfRib implements speaker.Handler.
func (r *Recorder) EndOfRib(_ *pb.Peer, family string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.eors = append(r.eors, family)
}

// Counts implements bmp.Counter.
func (r *Recorder) Counts(p *pb.Peer, counts []*pb.RouterCount) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts = append(r.counts, Counted{p, counts})
}

// Counted returns what routers counted.
func (r *Recorder) Counted() []Counted {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Counted(nil), r.counts...)
}

// Ups returns the peers that came up.
func (r *Recorder) Ups() []*pb.Peer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*pb.Peer(nil), r.ups...)
}

// Reasons returns why peers went down.
func (r *Recorder) Reasons() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reasons...)
}

// Ends returns what is known about the routes of the peers that went down.
func (r *Recorder) Ends() []speaker.End {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]speaker.End(nil), r.ends...)
}

// EORs returns the families whose End-of-RIB arrived.
func (r *Recorder) EORs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.eors...)
}

// Find returns the latest record for a route.
func (r *Recorder) Find(family, rd, nlri string, withdrawn bool) (Recorded, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.routes) - 1; i >= 0; i-- {
		x := r.routes[i].Route
		if x.GetFamily() == family && x.GetRd() == rd && x.GetNlri() == nlri && x.GetWithdrawn() == withdrawn {
			return r.routes[i], true
		}
	}
	return Recorded{}, false
}

// All returns every record.
func (r *Recorder) All() []Recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Recorded(nil), r.routes...)
}

// Eventually waits for a condition with test-friendly defaults.
func Eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, 20*time.Second, 20*time.Millisecond, what)
}
