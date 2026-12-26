package sim

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"iter"
	"math"
	"net/netip"
	"slices"
	"sync"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
)

// ASN is the simulated provider's AS number.
const ASN = 64500

// Origin AS numbers come from a range nobody has been assigned, so that no
// real network shows up as the culprit of a staged incident.
const (
	firstOrigin = 420000
	origins     = 30000
	badActor    = 455666
	leakingAS   = 455100
)

type exit struct {
	as        uint32
	neighbor  netip.Addr
	localPref uint32
	community uint32
}

type site struct {
	name  string
	id    netip.Addr
	x, y  float64 // Roughly degrees, for IGP distance.
	exits []exit
}

var sites = []site{
	{"ams-edge1", ip("10.255.0.1"), 4.9, 52.4, []exit{
		{1299, ip("203.0.113.1"), 100, ASN<<16 | 100}, {6939, ip("203.0.113.5"), 200, ASN<<16 | 200}}},
	{"fra-edge1", ip("10.255.0.2"), 8.7, 50.1, []exit{{3356, ip("203.0.113.9"), 100, ASN<<16 | 100}}},
	{"lon-edge1", ip("10.255.0.3"), -0.1, 51.5, []exit{{2914, ip("203.0.113.13"), 100, ASN<<16 | 100}}},
	{"nyc-edge1", ip("10.255.0.4"), -74, 40.7, []exit{{174, ip("203.0.113.17"), 100, ASN<<16 | 100}}},
	{"par-core1", ip("10.255.0.5"), 2.3, 48.9, nil},
	{"mad-core1", ip("10.255.0.6"), -3.7, 40.4, nil},
}

type destination struct {
	prefix netip.Prefix
	origin uint32
	salt   uint32 // Changes which networks carry it, and how.
	gone   bool
	forced []uint32 // Overrides every path.
	mark   uint16   // One more community, unless zero.
}

// Internet is the global table as each site sees it.
type Internet struct {
	mu     sync.RWMutex
	dests  []destination
	down   map[uint32]bool // Neighbor AS numbers whose sessions are down.
	cache  map[attrKey]*Attrs
	marked map[*Attrs]*Attrs // What reflected makes of them.
}

type attrKey struct {
	site, exit int
	path       string
	external   bool
}

func hash(parts ...any) uint32 {
	h := fnv.New32a()
	_, _ = fmt.Fprint(h, parts...)
	return h.Sum32()
}

// Real services, so that a demonstration finds what people type first.
var famous = []destination{
	{prefix: netip.MustParsePrefix("1.1.1.0/24"), origin: 13335}, {prefix: netip.MustParsePrefix("8.8.8.0/24"), origin: 15169},
	{prefix: netip.MustParsePrefix("9.9.9.0/24"), origin: 19281}, {prefix: netip.MustParsePrefix("193.0.0.0/21"), origin: 3333},
	{prefix: netip.MustParsePrefix("2606:4700::/32"), origin: 13335}, {prefix: netip.MustParsePrefix("2001:4860::/32"), origin: 15169},
}

// ours is what the network announces itself, with the AS and the longest prefix
// of its authorization. One of them is wrong, one is missing, one is too loose.
var ours = []struct {
	prefix string
	roa    uint32
	max    int
}{
	{"5.44.0.0/20", ASN, 20}, {"5.44.16.0/20", ASN, 20}, {"5.44.32.0/21", ASN, 21}, {"5.44.40.0/22", ASN, 24}, {"5.44.44.0/23", 0, 0},
	{"5.44.46.0/24", 64501, 24}, {"5.44.47.0/24", ASN, 24}, {"2a05:4400::/32", ASN, 32}, {"2a05:4401::/36", 0, 0},
}

// staged is how many destinations come before the ordinary ones. The last of
// them is squatted: it lies in Unassigned, and shows only during its incident.
var staged = 1 + len(famous) + len(ours) + 1

// Unassigned is address space that nobody was given, for the server to load.
const Unassigned = "5.45.0.0/16\n"

// NewInternet builds a table of n destinations, a tenth of them IPv6.
func NewInternet(n int) *Internet {
	w := &Internet{down: map[uint32]bool{}, cache: map[attrKey]*Attrs{}, marked: map[*Attrs]*Attrs{}}
	w.dests = append(w.dests, destination{prefix: netip.MustParsePrefix("0.0.0.0/0")})
	w.dests = append(w.dests, famous...)
	for _, o := range ours {
		w.dests = append(w.dests, destination{prefix: netip.MustParsePrefix(o.prefix), origin: ASN})
	}
	w.dests = append(w.dests, destination{prefix: netip.MustParsePrefix("5.45.8.0/22"), forced: []uint32{badActor}, gone: true})
	lengths := []int{24, 24, 24, 24, 24, 23, 22, 22, 21, 20, 19, 18, 17, 16}
	// Walking the space in /16 steps keeps prefixes from overlapping.
	for i := 0; len(w.dests) < n; i++ {
		h := hash("p", i)
		d := destination{origin: firstOrigin + h%origins}
		if i%10 == 9 {
			a := [16]byte{0x2a, byte(i >> 20 & 0x0f), byte(i >> 12), byte(i >> 4), byte(i << 4)}
			d.prefix = netip.PrefixFrom(netip.AddrFrom16(a), 44+int(h%5)).Masked()
		} else {
			slot := i % (180 * 256)
			sub := i / (180 * 256)
			a := [4]byte{byte(20 + slot/256), byte(slot), byte(sub * 37), 0} //nolint:gosec // wraps on purpose
			if a[0] == 100 || a[0] == 127 || a[0] == 169 || a[0] == 172 || a[0] == 192 || a[0] == 193 || a[0] == 198 {
				continue
			}
			bits := lengths[int(h)%len(lengths)]
			if sub > 0 {
				bits = 24
			}
			d.prefix = netip.PrefixFrom(netip.AddrFrom4(a), bits).Masked()
		}
		w.dests = append(w.dests, d)
	}
	return w
}

// Len returns the number of destinations.
func (w *Internet) Len() int { return len(w.dests) }

func (w *Internet) edit(key int, f func(*destination)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f(&w.dests[key])
}

// path returns what a neighbor announces for a destination, or nil.
func (w *Internet) path(d *destination, as uint32) []uint32 {
	switch {
	case w.down[as] || d.gone:
		return nil
	case d.origin == ASN: // From inside, on any router.
		return []uint32{}
	case d.forced != nil:
		return append([]uint32{as}, d.forced...)
	case d.origin == 0: // The default route comes from transit.
		if as == 6939 {
			return nil
		}
		return []uint32{as}
	}
	if d.origin < firstOrigin { // Every transit is as good, so each site picks its nearest.
		if as == 6939 {
			return nil
		}
		return []uint32{as, d.origin}
	}
	h := hash(d.prefix, as, d.salt)
	if as == 6939 && h%3 != 0 || h%10 == 0 {
		return nil // Peers carry less than transit, and nobody carries all.
	}
	p := []uint32{as}
	for i := range h / 10 % 3 {
		p = append(p, firstOrigin+origins+hash("transit", as, h/100%40+i)%200)
	}
	p = append(p, d.origin)
	if h%17 == 0 {
		p = append(p, d.origin, d.origin) // Prepending.
	}
	return p
}

type choice struct {
	site, exit int
	path       []uint32
}

// best decides like a router at the site: local preference, path length,
// external over internal, then the nearest exit.
func (w *Internet) best(d *destination, atX, atY float64) (choice, bool) {
	var win choice
	score := math.Inf(1)
	for s := range sites {
		for e, x := range sites[s].exits {
			p := w.path(d, x.as)
			if p == nil {
				continue
			}
			dist := math.Hypot(sites[s].x-atX, sites[s].y-atY) + float64(e)/10
			if v := -1e9*float64(x.localPref) + 1e4*float64(len(p)) + dist; v < score {
				score, win = v, choice{s, e, p}
			}
		}
	}
	return win, !math.IsInf(score, 1)
}

func (w *Internet) attrs(c choice, external bool) *Attrs {
	k := attrKey{c.site, c.exit, fmt.Sprint(c.path), external}
	w.mu.Lock()
	defer w.mu.Unlock()
	if a := w.cache[k]; a != nil {
		return a
	}
	if len(w.cache) > 200_000 {
		clear(w.cache)
	}
	x := sites[c.site].exits[c.exit]
	a := &Attrs{NextHop: sites[c.site].id, Path: c.path, LocalPref: x.localPref, Comms: []uint32{x.community, ASN<<16 | uint32(1000+c.site)}, //nolint:gosec // a handful of sites
		Large: []*bgp.LargeCommunity{{ASN: ASN, LocalData1: 1, LocalData2: uint32(c.site + 1)}}} //nolint:gosec // a handful of sites
	if external {
		a.NextHop = x.neighbor
	}
	// Some networks send what most tools do not show: only-to-customer, an
	// aggregator, and an attribute that nobody knows.
	const optional = bgp.BGP_ATTR_FLAG_OPTIONAL | bgp.BGP_ATTR_FLAG_TRANSITIVE
	switch {
	case len(c.path) > 0 && c.exit == 1:
		a.Other = append(a.Other, bgp.NewPathAttributeUnknown(optional, 35, binary.BigEndian.AppendUint32(nil, c.path[0])))
	case len(c.path) > 2 && c.path[len(c.path)-1]%7 == 0:
		a.Other = append(a.Other, bgp.NewPathAttributeUnknown(optional|bgp.BGP_ATTR_FLAG_PARTIAL, 99, []byte("bgpx")))
	case len(c.path) > 2 && c.path[len(c.path)-1]%5 == 0:
		a.Other = append(a.Other, must(bgp.NewPathAttributeAggregator(c.path[len(c.path)-1], netip.AddrFrom4([4]byte{192, 0, 2, 1}))))
	}
	w.cache[k] = a
	return a
}

func (w *Internet) route(d *destination, a *Attrs) []Route {
	if a != nil && d.mark != 0 {
		marked := *a
		marked.Comms = append(slices.Clone(a.Comms), ASN<<16|uint32(d.mark))
		a = &marked
	}
	r := Route{Family: bgp.RF_IPv4_UC, NLRI: must(bgp.NewIPAddrPrefix(d.prefix)), Attrs: a}
	if d.prefix.Addr().Is6() {
		r.Family = bgp.RF_IPv6_UC
		if a != nil {
			six := *a
			b := six.NextHop.As4()
			six.NextHop = netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0xff, 0xff, 10: 0, 11: 0, 12: b[0], 13: b[1], 14: b[2], 15: b[3]})
			r.Attrs = &six
		}
	}
	return []Route{r}
}

// view adapts the table to one session.
type view struct {
	*Internet
	get func(d *destination) *Attrs
}

func (v view) Keys() iter.Seq[int] {
	return func(yield func(int) bool) {
		for i := range v.dests {
			if !yield(i) {
				return
			}
		}
	}
}

func (v view) Get(key int) []Route {
	v.mu.RLock()
	d := v.dests[key]
	v.mu.RUnlock()
	return v.route(&d, v.get(&d))
}

// decided calls f with a consistent view of link state.
func (w *Internet) decided(d *destination, x, y float64) (choice, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.best(d, x, y)
}

// Selected is what a site chose, as it tells an iBGP neighbor.
func (w *Internet) Selected(at int) Table { return w.SelectedFrom(sites[at].x, sites[at].y) }

// SelectedFrom is what a router at some place chose.
func (w *Internet) SelectedFrom(x, y float64) Table {
	return view{w, func(d *destination) *Attrs {
		c, ok := w.decided(d, x, y)
		if !ok {
			return nil
		}
		return w.attrs(c, false)
	}}
}

// Reflected is what a router at some place chose from what the reflector sent.
func (w *Internet) Reflected(x, y float64) Table {
	return view{w, func(d *destination) *Attrs {
		c, ok := w.decided(d, x, y)
		if !ok {
			return nil
		}
		return w.reflected(w.attrs(c, false))
	}}
}

// reflected returns the attributes with the marks of the route reflector. Equal
// ones share a pointer, so that sessions can pack them into one message.
func (w *Internet) reflected(a *Attrs) *Attrs {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := w.marked[a]
	if b == nil {
		if len(w.marked) > 200_000 {
			clear(w.marked)
		}
		x := *a
		x.Originator, b = a.NextHop, &x
		w.marked[a] = b
	}
	return b
}

// LocRIB is what a site chose, with the next hop it uses.
func (w *Internet) LocRIB(at int) Table {
	return view{w, func(d *destination) *Attrs {
		c, ok := w.decided(d, sites[at].x, sites[at].y)
		if !ok {
			return nil
		}
		return w.attrs(c, c.site == at)
	}}
}

// Received is what a neighbor announces to a site.
func (w *Internet) Received(at, e int) Table {
	return view{w, func(d *destination) *Attrs {
		w.mu.RLock()
		p := w.path(d, sites[at].exits[e].as)
		w.mu.RUnlock()
		if len(p) == 0 {
			return nil
		}
		return w.attrs(choice{at, e, p}, true)
	}}
}

// WriteROAs exports authorizations for two thirds of the table.
func (w *Internet) WriteROAs(out io.Writer) error {
	type roa struct {
		ASN    string `json:"asn"`
		Prefix string `json:"prefix"`
		Max    int    `json:"maxLength"`
		TA     string `json:"ta"`
	}
	type aspa struct {
		Customer  uint32   `json:"customer"`
		Providers []uint32 `json:"providers"`
	}
	var doc struct {
		ROAs  []roa  `json:"roas"`
		ASPAs []aspa `json:"aspas"`
	}
	for _, o := range ours {
		if o.roa != 0 {
			doc.ROAs = append(doc.ROAs, roa{fmt.Sprintf("AS%d", o.roa), o.prefix, o.max, "simulated"})
		}
	}
	// Enough to tell that the leaking network gives its providers' routes away.
	doc.ASPAs = []aspa{{firstOrigin + 7, []uint32{6453}}, {leakingAS, []uint32{6453, 174, 1299, 2914, 3356, 6939}}}
	for _, free := range []uint32{174, 1299, 2914, 3356, 6453, 6939} {
		doc.ASPAs = append(doc.ASPAs, aspa{free, []uint32{0}})
	}
	for i := range w.dests {
		d := &w.dests[i]
		if d.origin != 0 && d.origin != ASN && (d.origin < firstOrigin || hash("roa", i)%3 > 0) {
			doc.ROAs = append(doc.ROAs, roa{fmt.Sprintf("AS%d", d.origin), d.prefix.String(), d.prefix.Bits(), "simulated"})
		}
	}
	if err := json.NewEncoder(out).Encode(doc); err != nil {
		return fmt.Errorf("write ROAs: %w", err)
	}
	return nil
}
