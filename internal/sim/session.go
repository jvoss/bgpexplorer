// Package sim plays a small service provider network for demonstrations and
// load tests. It opens real BGP and BMP sessions to a collector.
package sim

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/osrg/gobgp/v4/pkg/packet/bmp"
)

// Route is one announcement, or a withdrawal when Attrs is nil.
type Route struct {
	Family bgp.Family
	NLRI   bgp.NLRI
	Attrs  *Attrs
}

// Attrs are the attributes of a route. Routes that share a pointer are packed
// into the same messages.
type Attrs struct {
	NextHop    netip.Addr
	Path       []uint32
	LocalPref  uint32
	MED        uint32
	Comms      []uint32
	Large      []*bgp.LargeCommunity
	Ext        []bgp.ExtendedCommunityInterface
	Originator netip.Addr
	PMSI       *bgp.PathAttributePmsiTunnel
	Other      []bgp.PathAttributeInterface
}

// Table is what a router announces. Keys name destinations; Get returns the
// current state of one, so a change is just a key.
type Table interface {
	Keys() iter.Seq[int]
	Get(key int) []Route
}

// Router is a simulated BGP speaker.
type Router struct {
	Name     string
	Source   netip.Addr // Local address; it identifies the router.
	ID       netip.Addr
	ASN      uint32
	Families []bgp.Family
	Table    Table
	Log      *slog.Logger

	mu      sync.Mutex
	queue   map[int]bool
	wake    chan struct{}
	stopped bool
	drop    context.CancelFunc
}

const perMessage = 100

// Change tells the router that a destination has a new state.
func (r *Router) Change(keys ...int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.queue == nil {
		return // Not connected; the full table follows.
	}
	for _, k := range keys {
		r.queue[k] = true
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Stop ends the session and keeps it down until Resume.
func (r *Router) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	if r.drop != nil {
		r.drop()
	}
}

// Resume lets a stopped router connect again.
func (r *Router) Resume() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = false
}

// writer sends one UPDATE in the framing of its protocol.
type writer func(*bgp.BGPMessage) error

// Run keeps a session open until the context ends. connect performs the
// protocol's opening and returns how to send updates.
func (r *Router) Run(ctx context.Context, addr string, connect func(net.Conn) (writer, error)) {
	for ctx.Err() == nil {
		r.mu.Lock()
		stopped := r.stopped
		r.mu.Unlock()
		if !stopped {
			if err := r.session(ctx, addr, connect); err != nil && ctx.Err() == nil {
				r.Log.Info("session ended", "router", r.Name, "error", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (r *Router) session(ctx context.Context, addr string, connect func(net.Conn) (writer, error)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := net.Dialer{LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(r.Source, 0)), Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close() }()
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	send, err := connect(conn)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.queue, r.wake, r.drop = map[int]bool{}, make(chan struct{}, 1), cancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.queue, r.drop = nil, nil
		r.mu.Unlock()
	}()
	start := time.Now()
	n, err := r.send(send, r.Table.Keys())
	if err != nil {
		return err
	}
	for _, f := range r.Families {
		if err := send(bgp.NewEndOfRib(f)); err != nil {
			return err
		}
	}
	r.Log.Info("sent table", "router", r.Name, "routes", n, "took", time.Since(start).Round(time.Millisecond))
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-r.wake:
		}
		r.mu.Lock()
		keys := r.queue
		r.queue = map[int]bool{}
		r.mu.Unlock()
		if _, err := r.send(send, func(yield func(int) bool) {
			for k := range keys {
				if !yield(k) {
					return
				}
			}
		}); err != nil {
			return err
		}
	}
}

func (r *Router) send(w writer, keys iter.Seq[int]) (int, error) {
	type group struct {
		family bgp.Family
		attrs  *Attrs
	}
	pending := map[group][]bgp.PathNLRI{}
	sent, held := 0, 0
	flush := func(g group) error {
		n := pending[g]
		delete(pending, g)
		held -= len(n)
		sent += len(n)
		return w(update(g.family, g.attrs, n))
	}
	for k := range keys {
		for _, rt := range r.Table.Get(k) {
			g := group{rt.Family, rt.Attrs}
			pending[g] = append(pending[g], bgp.PathNLRI{NLRI: rt.NLRI})
			held++
			if len(pending[g]) == perMessage {
				if err := flush(g); err != nil {
					return sent, err
				}
			}
		}
		if held > 100_000 {
			for g := range pending {
				if err := flush(g); err != nil {
					return sent, err
				}
			}
		}
	}
	for g := range pending {
		if err := flush(g); err != nil {
			return sent, err
		}
	}
	return sent, nil
}

func update(f bgp.Family, a *Attrs, nlri []bgp.PathNLRI) *bgp.BGPMessage {
	classic := f == bgp.RF_IPv4_UC
	if a == nil {
		if classic {
			return bgp.NewBGPUpdateMessage(nlri, nil, nil)
		}
		return bgp.NewBGPUpdateMessage(nil, []bgp.PathAttributeInterface{must(bgp.NewPathAttributeMpUnreachNLRI(f, nlri))}, nil)
	}
	attrs := []bgp.PathAttributeInterface{bgp.NewPathAttributeOrigin(bgp.BGP_ORIGIN_ATTR_TYPE_IGP)}
	var segs []bgp.AsPathParamInterface
	if len(a.Path) > 0 {
		segs = append(segs, bgp.NewAs4PathParam(bgp.BGP_ASPATH_ATTR_TYPE_SEQ, a.Path))
	}
	attrs = append(attrs, bgp.NewPathAttributeAsPath(segs))
	if classic {
		attrs = append(attrs, must(bgp.NewPathAttributeNextHop(a.NextHop)))
	}
	if a.MED > 0 {
		attrs = append(attrs, bgp.NewPathAttributeMultiExitDisc(a.MED))
	}
	if a.LocalPref > 0 {
		attrs = append(attrs, bgp.NewPathAttributeLocalPref(a.LocalPref))
	}
	if len(a.Comms) > 0 {
		attrs = append(attrs, bgp.NewPathAttributeCommunities(a.Comms))
	}
	if a.Originator.IsValid() {
		attrs = append(attrs, must(bgp.NewPathAttributeOriginatorId(a.Originator)), must(bgp.NewPathAttributeClusterList([]netip.Addr{ip("10.255.0.10")})))
	}
	if !classic {
		attrs = append(attrs, must(bgp.NewPathAttributeMpReachNLRI(f, nlri, a.NextHop)))
	}
	if len(a.Ext) > 0 {
		attrs = append(attrs, bgp.NewPathAttributeExtendedCommunities(a.Ext))
	}
	attrs = append(attrs, a.Other...)
	if a.PMSI != nil {
		attrs = append(attrs, a.PMSI)
	}
	if len(a.Large) > 0 {
		attrs = append(attrs, bgp.NewPathAttributeLargeCommunities(a.Large))
	}
	if classic {
		return bgp.NewBGPUpdateMessage(nil, attrs, nlri)
	}
	return bgp.NewBGPUpdateMessage(nil, attrs, nil)
}

// must unwraps constructors that fail only for values this package never uses.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ip(s string) netip.Addr { return netip.MustParseAddr(s) }

func (r *Router) open() *bgp.BGPMessage {
	caps := make([]bgp.ParameterCapabilityInterface, 0, 2+len(r.Families))
	caps = append(caps, bgp.NewCapFourOctetASNumber(r.ASN), bgp.NewCapRouteRefresh(), bgp.NewCapFQDN(r.Name, ""))
	for _, f := range r.Families {
		caps = append(caps, bgp.NewCapMultiProtocol(f))
	}
	as := uint16(bgp.AS_TRANS)
	if r.ASN < 1<<16 {
		as = uint16(r.ASN)
	}
	return must(bgp.NewBGPOpenMessage(as, 90, r.ID, []bgp.OptionParameterInterface{bgp.NewOptionParameterCapability(caps)}))
}

// BGP opens a BGP session.
func (r *Router) BGP(conn net.Conn) (writer, error) {
	var mu sync.Mutex
	send := func(m *bgp.BGPMessage) error {
		b, err := m.Serialize()
		if err != nil {
			return fmt.Errorf("encode message: %w", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if _, err := conn.Write(b); err != nil {
			return fmt.Errorf("send message: %w", err)
		}
		return nil
	}
	if err := send(r.open()); err != nil {
		return nil, err
	}
	for _, want := range []uint8{bgp.BGP_MSG_OPEN, bgp.BGP_MSG_KEEPALIVE} {
		got, err := readType(conn)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("collector refused the session (message type %d)", got)
		}
		if want == bgp.BGP_MSG_OPEN {
			if err := send(bgp.NewBGPKeepAliveMessage()); err != nil {
				return nil, err
			}
		}
	}
	go func() { // Read until the collector goes away.
		defer func() { _ = conn.Close() }()
		for {
			if _, err := readType(conn); err != nil {
				return
			}
		}
	}()
	go func() {
		for send(bgp.NewBGPKeepAliveMessage()) == nil {
			time.Sleep(20 * time.Second)
		}
	}()
	return send, nil
}

func readType(r io.Reader) (uint8, error) {
	h := make([]byte, bgp.BGP_HEADER_LENGTH)
	if _, err := io.ReadFull(r, h); err != nil {
		return 0, fmt.Errorf("read message: %w", err)
	}
	n := int(h[16])<<8 | int(h[17])
	if n < len(h) {
		return 0, errors.New("read message: bad length")
	}
	if _, err := io.CopyN(io.Discard, r, int64(n-len(h))); err != nil {
		return 0, fmt.Errorf("read message: %w", err)
	}
	return h[18], nil
}

// BMP opens a monitoring session for one view of the router: a neighbor's
// Adj-RIB-In, or the Loc-RIB when the neighbor has no address.
func (r *Router) BMP(neighbor netip.Addr, as uint32) func(net.Conn) (writer, error) {
	return func(conn net.Conn) (writer, error) {
		kind, id := bmp.BMP_PEER_TYPE_GLOBAL, neighbor
		if !neighbor.IsValid() {
			kind, as, neighbor, id = bmp.BMP_PEER_TYPE_LOCAL_RIB, r.ASN, netip.IPv4Unspecified(), r.ID
		}
		header := func() bmp.BMPPeerHeader {
			return *bmp.NewBMPPeerHeader(kind, 0, 0, neighbor, as, id, float64(time.Now().UnixMicro())/1e6)
		}
		send := func(m *bmp.BMPMessage) error {
			b, err := m.Serialize()
			if err != nil {
				return fmt.Errorf("encode BMP message: %w", err)
			}
			if _, err := conn.Write(b); err != nil {
				return fmt.Errorf("send BMP message: %w", err)
			}
			return nil
		}
		their := &Router{ASN: as, ID: id, Families: r.Families}
		for _, m := range []*bmp.BMPMessage{
			bmp.NewBMPInitiation([]bmp.BMPInfoTLVInterface{bmp.NewBMPInfoTLVString(bmp.BMP_INIT_TLV_TYPE_SYS_NAME, r.Name)}),
			bmp.NewBMPPeerUpNotification(header(), r.ID, 179, 40000, r.open(), their.open()),
		} {
			if err := send(m); err != nil {
				return nil, err
			}
		}
		return func(m *bgp.BGPMessage) error { return send(bmp.NewBMPRouteMonitoring(header(), m)) }, nil
	}
}
