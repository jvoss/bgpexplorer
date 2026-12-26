package sim

import (
	"context"
	"iter"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
)

// Config sets up a demonstration.
type Config struct {
	BGP       string // Collector addresses.
	BMP       string
	Prefixes  int
	Churn     float64       // Destinations that change per second.
	Settle    time.Duration // Quiet time before the first incident.
	Incidents time.Duration // Time between incidents; zero disables them.
	Log       *slog.Logger
	Second    string // Another collector that the sites and the reflector also peer with.
	Fleet     int    // Extra routers, spread over many cities.
	VPNs      int    // Extra customer VPNs on those routers.
	// Speed divides the duration of incidents. Zero means one.
	Speed float64
}

// Network is the running demonstration.
type Network struct {
	cfg      Config
	Internet *Internet
	Services *Services

	views    []*Router // Everything that carries the global table.
	edges    []*Router // The BGP session of each site.
	services []*Router
	run      []func(context.Context)
}

// both joins the global table and the service routes of one session. Service
// keys follow the global ones.
type both struct {
	global   view
	services only
}

func (b both) Keys() iter.Seq[int] {
	return func(yield func(int) bool) {
		for k := range b.global.Keys() {
			if !yield(k) {
				return
			}
		}
		for k := range b.services.Keys() {
			if !yield(b.global.Len() + k) {
				return
			}
		}
	}
}

func (b both) Get(k int) []Route {
	if n := b.global.Len(); k >= n {
		return b.services.Get(k - n)
	}
	return b.global.Get(k)
}

// NewNetwork builds the network. Each router uses its own loopback source
// address: 127.0.1.1 upward for sites, 127.0.1.10 for the reflector.
func NewNetwork(cfg Config) *Network {
	n := &Network{cfg: cfg, Internet: NewInternet(cfg.Prefixes), Services: NewServices()}
	n.Services.customerRoutes(cfg.VPNs, cfg.Fleet)
	global := []bgp.Family{bgp.RF_IPv4_UC, bgp.RF_IPv6_UC}
	vpn := []bgp.Family{bgp.RF_IPv4_VPN, bgp.RF_IPv6_VPN}
	services := []bgp.Family{bgp.RF_IPv4_VPN, bgp.RF_IPv6_VPN, bgp.RF_EVPN}
	for i, s := range sites {
		src := netip.AddrFrom4([4]byte{127, 0, 1, byte(i + 1)})
		sel, _ := n.Internet.Selected(i).(view)
		r := &Router{Name: s.name, Source: src, ID: s.id, ASN: ASN, Families: append(append([]bgp.Family{}, global...), vpn...),
			Table: both{sel, only{n.Services, vpn}}, Log: cfg.Log}
		n.edges, n.views = append(n.edges, r), append(n.views, r)
		n.run = append(n.run, func(ctx context.Context) { r.Run(ctx, cfg.BGP, r.BGP) })
		if cfg.BMP == "" || i > 1 { // Two routers also speak BMP.
			continue
		}
		loc := &Router{Name: s.name, Source: src, ID: s.id, ASN: ASN, Families: global, Table: n.Internet.LocRIB(i), Log: cfg.Log}
		n.views = append(n.views, loc)
		n.run = append(n.run, func(ctx context.Context) { loc.Run(ctx, cfg.BMP, loc.BMP(netip.Addr{}, 0)) })
		for e, x := range s.exits {
			in := &Router{Name: s.name, Source: src, ID: s.id, ASN: ASN, Families: global, Table: n.Internet.Received(i, e), Log: cfg.Log}
			n.views = append(n.views, in)
			n.run = append(n.run, func(ctx context.Context) { in.Run(ctx, cfg.BMP, in.BMP(x.neighbor, x.as)) })
		}
	}
	rr := &Router{Name: "rr1", Source: ip("127.0.1.10"), ID: ip("10.255.0.10"), ASN: ASN, Families: services, Table: n.Services, Log: cfg.Log}
	n.services = []*Router{rr}
	if cfg.Second != "" {
		n.redundant()
	}
	n.fleet()
	n.run = append(n.run, func(ctx context.Context) { rr.Run(ctx, cfg.BGP, rr.BGP) })
	return n
}

// redundant repeats the BGP sessions towards the second collector.
func (n *Network) redundant() {
	again := func(r *Router) *Router {
		c := &Router{Name: r.Name, Source: r.Source, ID: r.ID, ASN: r.ASN, Families: r.Families, Table: r.Table, Log: r.Log}
		n.run = append(n.run, func(ctx context.Context) { c.Run(ctx, n.cfg.Second, c.BGP) })
		return c
	}
	for _, r := range slices.Clone(n.edges) {
		c := again(r)
		n.edges, n.views = append(n.edges, c), append(n.views, c)
	}
	n.services = append(n.services, again(n.services[0]))
}

func (n *Network) addView(r *Router) {
	n.views = append(n.views, r)
	n.run = append(n.run, func(ctx context.Context) { r.Run(ctx, n.cfg.BGP, r.BGP) })
}

// Run plays until the context ends.
func (n *Network) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, f := range n.run {
		wg.Go(func() { f(ctx) })
	}
	if n.cfg.Churn > 0 {
		wg.Go(func() { n.churn(ctx) })
	}
	if n.cfg.Incidents > 0 {
		wg.Go(func() { n.incidents(ctx) })
	}
	wg.Wait()
}

func (n *Network) changed(keys ...int) {
	for _, r := range n.views {
		r.Change(keys...)
	}
}

func (n *Network) serviceChanged(k int) {
	for _, r := range n.services {
		r.Change(k)
	}
	for _, r := range n.edges {
		r.Change(n.Internet.Len() + k)
	}
}

// wait pauses within an incident.
func (n *Network) wait(ctx context.Context, d time.Duration) bool {
	if n.cfg.Speed > 0 {
		d = time.Duration(float64(d) / n.cfg.Speed)
	}
	return pause(ctx, d)
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (n *Network) churn(ctx context.Context) {
	for pause(ctx, time.Duration(float64(time.Second)/n.cfg.Churn*(0.2+1.6*rand.Float64()))) { //nolint:gosec // jitter
		k := len(famous) + 1 + rand.IntN(n.Internet.Len()-len(famous)-1) //nolint:gosec // jitter
		n.Internet.edit(k, func(d *destination) { d.salt++ })
		n.changed(k)
	}
}

// Incident is a staged problem. It starts something and returns once it is
// over.
type Incident struct {
	Name string
	Play func(ctx context.Context, n *Network)
}

// Incidents lists the staged problems in order.
func Incidents() []Incident {
	return []Incident{
		{"origin hijack", func(ctx context.Context, n *Network) {
			n.force(ctx, 60*time.Second, n.pick(101, 1), []uint32{badActor})
		}},
		{"flapping prefix", func(ctx context.Context, n *Network) {
			k := n.pick(202, 1)
			for i := range 24 {
				n.Internet.edit(k[0], func(d *destination) { d.gone = i%2 == 0 })
				n.changed(k...)
				if !n.wait(ctx, 2*time.Second) {
					break
				}
			}
			n.Internet.edit(k[0], func(d *destination) { d.gone = false })
			n.changed(k...)
		}},
		{"communities that keep changing", func(ctx context.Context, n *Network) {
			k := n.pick(252, 1)
			for i := range uint16(24) {
				n.Internet.edit(k[0], func(d *destination) { d.mark = 2000 + i%2 })
				n.changed(k...)
				if !n.wait(ctx, 2*time.Second) {
					break
				}
			}
			n.Internet.edit(k[0], func(d *destination) { d.mark = 0 })
			n.changed(k...)
		}},
		{"route leak", func(ctx context.Context, n *Network) {
			n.force(ctx, 60*time.Second, n.pick(303, 40), []uint32{leakingAS, 6453, firstOrigin + 7})
		}},
		{"squatting on unassigned addresses", func(ctx context.Context, n *Network) {
			for _, gone := range []bool{false, true} {
				n.Internet.edit(staged-1, func(d *destination) { d.gone = gone })
				n.changed(staged - 1)
				if !gone {
					n.wait(ctx, 60*time.Second)
				}
			}
		}},
		{"MAC moving between leaves", macMoves},
		{"customer route leak", customerLeak},
		{"core router restart", func(ctx context.Context, n *Network) {
			r := n.edges[4]
			r.Stop()
			n.wait(ctx, 40*time.Second)
			r.Resume()
		}},
		{"transit outage in Frankfurt", func(ctx context.Context, n *Network) {
			n.link(3356, true)
			n.wait(ctx, 90*time.Second)
			n.link(3356, false)
		}},
	}
}

func (n *Network) incidents(ctx context.Context) {
	if !n.wait(ctx, n.cfg.Settle) {
		return
	}
	for {
		for _, i := range Incidents() {
			n.cfg.Log.Info("staging incident", "name", i.Name)
			i.Play(ctx, n)
			if !n.wait(ctx, n.cfg.Incidents) {
				return
			}
		}
	}
}

// pick returns the same destinations every time, spread over the table.
func (n *Network) pick(seed, count int) []int {
	keys := make([]int, count)
	first := staged
	for i := range keys {
		keys[i] = first + (seed*7919+i*13)%(n.Internet.Len()-first)
	}
	return keys
}

func (n *Network) force(ctx context.Context, d time.Duration, keys []int, path []uint32) {
	for _, k := range keys {
		n.Internet.edit(k, func(d *destination) { d.forced = path })
	}
	n.changed(keys...)
	n.wait(ctx, d)
	for _, k := range keys {
		n.Internet.edit(k, func(d *destination) { d.forced = nil })
	}
	n.changed(keys...)
}

func (n *Network) link(as uint32, down bool) {
	n.Internet.mu.Lock()
	n.Internet.down[as] = down
	n.Internet.mu.Unlock()
	keys := make([]int, n.Internet.Len())
	for i := range keys {
		keys[i] = i
	}
	n.changed(keys...)
}

func macMoves(ctx context.Context, n *Network) {
	leaves := []netip.Addr{ip("10.255.1.1"), ip("10.255.1.3")}
	names := []string{"mover@1", "mover@3"}
	for i := range uint32(9) {
		to := (i + 1) % 2
		h := n.Services.host(leaves[to], 10010, blueMAC, ip("10.50.10.200"), i+1)
		n.serviceChanged(n.Services.set(names[to], h.Attrs))
		n.serviceChanged(n.Services.set(names[1-to], nil))
		if !n.wait(ctx, 4*time.Second) {
			return
		}
	}
}

func customerLeak(ctx context.Context, n *Network) {
	const name = "10.20.1.0/24@0"
	good := n.Services.attrs(name)
	bad := good
	bad.Ext = append(append([]bgp.ExtendedCommunityInterface{}, good.Ext...), rt(3001))
	n.serviceChanged(n.Services.set(name, &bad))
	n.wait(ctx, 90*time.Second)
	n.serviceChanged(n.Services.set(name, &good))
}

// Bulk is a plain table for load tests: every router sees the same prefixes
// over paths of its own.
type Bulk struct {
	Router uint32
	Routes int
}

// Keys implements Table.
func (b Bulk) Keys() iter.Seq[int] {
	return func(yield func(int) bool) {
		for i := range (b.Routes + 7) / 8 {
			if !yield(i) {
				return
			}
		}
	}
}

// Get returns eight routes that share attributes, which is close to the ratio
// in the real table.
func (b Bulk) Get(key int) []Route {
	h := hash(b.Router, key)
	a := &Attrs{NextHop: sites[b.Router%4].id, Path: []uint32{1299, 3356 + h%50, firstOrigin + hash(key)%origins}, LocalPref: 100, Comms: []uint32{ASN<<16 | h%200}}
	rs := make([]Route, 0, 8)
	for i := key * 8; i < min(key*8+8, b.Routes); i++ {
		n := uint32(20<<24 + i<<8)                                                                         //nolint:gosec // up to 200.0.0.0
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), 0}), 24) //nolint:gosec // octets
		rs = append(rs, Route{bgp.RF_IPv4_UC, must(bgp.NewIPAddrPrefix(p)), a})
	}
	return rs
}

// Load sends a bulk table from several routers and keeps the sessions up.
func Load(ctx context.Context, addr string, routers, routes int, log *slog.Logger) {
	var wg sync.WaitGroup
	for i := range routers {
		r := &Router{Name: "load", Source: netip.AddrFrom4([4]byte{127, 0, 2, byte(i + 1)}), ID: netip.AddrFrom4([4]byte{10, 254, 0, byte(i + 1)}),
			ASN: ASN, Families: []bgp.Family{bgp.RF_IPv4_UC}, Table: Bulk{uint32(i), routes}, Log: log}
		wg.Go(func() { r.Run(ctx, addr, r.BGP) })
	}
	wg.Wait()
}
