// Package bmp is a BGP Monitoring Protocol station (RFC 7854, 8671, 9069).
//
// Routers dial in and stream copies of the UPDATE messages they receive. The
// station feeds them into the same handler as direct BGP sessions.
package bmp

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/bits"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	gobmp "github.com/osrg/gobgp/v4/pkg/packet/bmp"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/damp"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/peerid"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

const (
	readBuffer = 256 << 10
	// A message holds one BGP PDU, or two OPENs and TLVs, plus headers. The
	// cap stops a hostile length field from allocating gigabytes.
	maxMessage = 1 << 20
	keepAlive  = 30 * time.Second
	bgpHeader  = bgp.BGP_HEADER_LENGTH
	// A router introduces itself at once, and finishes what it started.
	messageTimeout = time.Minute
	maxViews       = 20000 // Per session. Large route servers have a few thousand.
	maxSessions    = 64    // Per router.
	maxNonsense    = 1000
)

// Router is a monitored router, or a range of them.
type Router struct {
	Name   string
	Prefix netip.Prefix
	// Location says where the router stands. Left empty, Places decides.
	Location string
	Places   speaker.Places
	// Addresses the router uses as next hop, besides its own.
	Addresses []netip.Addr
	Password  string // TCP MD5 (RFC 2385), for routers that can sign BMP.
}

// Station accepts BMP sessions.
type Station struct {
	handler  speaker.Handler
	log      *slog.Logger
	gate     *damp.Gate
	idle     time.Duration
	patience time.Duration

	mu        sync.Mutex
	routers   []Router
	listeners []*net.TCPListener
	conns     map[net.Conn]*monitor
	wg        sync.WaitGroup
}

// New returns a station that admits only the listed routers.
func New(routers []Router, h speaker.Handler, log *slog.Logger) *Station {
	return &Station{routers: routers, handler: h, log: log, conns: map[net.Conn]*monitor{}, gate: damp.New(nil), patience: messageTimeout}
}

// SetTimeouts bounds how long a router may take to send one message, and how
// long it may stay silent. BMP has no keepalives and a stable router has
// nothing to say, so an idle limit is only for routers that send statistics.
// Zero keeps the default, which for silence is no limit.
func (s *Station) SetTimeouts(message, idle time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.patience, s.idle = cmp.Or(message, messageTimeout), idle
}

// Listen binds the station's addresses, all or none.
func (s *Station) Listen(ctx context.Context, addrs ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lc := net.ListenConfig{KeepAlive: keepAlive, Control: speaker.Protect(passwords(s.routers))}
	lc.SetMultipathTCP(false) // It knows no TCP MD5.
	var ls []*net.TCPListener
	drop := func() {
		for _, l := range ls {
			_ = l.Close()
		}
	}
	for _, addr := range addrs {
		l, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			drop()
			return fmt.Errorf("listen for BMP on %s: %w", addr, err)
		}
		tl, ok := l.(*net.TCPListener)
		if !ok {
			_ = l.Close()
			drop()
			return fmt.Errorf("listener for %s is not TCP", addr)
		}
		ls = append(ls, tl)
	}
	s.listeners = ls
	return nil
}

// Addrs returns the bound addresses.
func (s *Station) Addrs() []net.Addr {
	out := make([]net.Addr, len(s.listeners))
	for i, l := range s.listeners {
		out[i] = l.Addr()
	}
	return out
}

func passwords(rs []Router) map[netip.Prefix]string {
	out := map[netip.Prefix]string{}
	for i := range rs {
		out[rs[i].Prefix] = rs[i].Password
	}
	return out
}

// SetRouters replaces the admission list. Routers whose entry did not change
// stay connected.
func (s *Station) SetRouters(routers []Router) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := speaker.ApplyKeys(s.listeners, passwords(s.routers), passwords(routers)); err != nil {
		return fmt.Errorf("protect BMP: %w", err)
	}
	s.routers = routers
	s.gate.Reset()
	told := map[netip.Addr]bool{}
	for conn, m := range s.conns {
		r, ok := s.match(m.router)
		if !ok || r.Prefix != m.entry.Prefix || r.Name != m.entry.Name || r.Password != m.entry.Password {
			m.unwanted.Store(true)
			_ = conn.Close()
			continue
		}
		about := r.about()
		if reflect.DeepEqual(m.about.Swap(about), about) || told[m.router] {
			continue
		}
		told[m.router] = true
		if d, ok := s.handler.(speaker.Describer); ok {
			go d.Describe("bmp", m.router.String(), *about) // It may wait for a full spool.
		}
	}
	return nil
}

func (r *Router) about() *speaker.About {
	a := &speaker.About{Location: r.Location, Addresses: make([]string, len(r.Addresses))}
	for i, x := range r.Addresses {
		a.Addresses[i] = x.String()
	}
	return a
}

// Serve accepts sessions until the context ends.
func (s *Station) Serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() {
		for _, l := range s.listeners {
			_ = l.Close()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for c := range s.conns {
			_ = c.Close()
		}
	})
	defer stop()
	var accepting sync.WaitGroup
	for _, l := range s.listeners {
		accepting.Go(func() { s.accept(ctx, l) })
	}
	accepting.Wait()
	s.wg.Wait()
	return nil
}

func (s *Station) accept(ctx context.Context, l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			s.log.Warn("BMP accept failed", "error", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		s.admit(ctx, conn)
	}
}

func (s *Station) admit(ctx context.Context, conn net.Conn) {
	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		_ = conn.Close()
		return
	}
	addr := ap.Addr().Unmap().WithZone("")
	s.mu.Lock()
	defer s.mu.Unlock()
	router, ok := s.match(addr)
	if !ok || ctx.Err() != nil {
		s.log.Warn("refused BMP connection from unconfigured address", "router", addr)
		_ = conn.Close()
		return
	}
	if wait := s.gate.Wait(addr); wait > 0 || s.count(addr) >= maxSessions {
		s.log.Debug("refused a router that keeps reconnecting", "router", addr, "for", wait.String())
		_ = conn.Close()
		return
	}
	m := newMonitor(router, addr, s.handler, s.log)
	s.conns[conn] = m
	patience, idle := s.patience, s.idle
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		began := time.Now()
		m.run(conn, patience, idle)
		_ = conn.Close()
		if ctx.Err() == nil {
			if wait := s.gate.Ended(addr, time.Since(began), false); wait > 0 {
				s.log.Warn("router keeps reconnecting, refusing it for a while", "router", addr, "for", wait.String())
			}
		}
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
	}()
}

func (s *Station) count(addr netip.Addr) int {
	n := 0
	for _, m := range s.conns {
		if m.router == addr {
			n++
		}
	}
	return n
}

func (s *Station) match(addr netip.Addr) (Router, bool) {
	var best Router
	found := false
	for _, r := range s.routers {
		if r.Prefix.Contains(addr) && (!found || r.Prefix.Bits() > best.Prefix.Bits()) {
			best, found = r, true
		}
	}
	best.Location, best.Places = cmp.Or(best.Location, best.Places.Find(addr)), nil
	return best, found
}

// ribKey identifies one monitored RIB within a BMP session. The address and
// distinguisher alone are not enough: a router can send pre- and post-policy
// views of the same peer.
type ribKey struct {
	addr netip.Addr
	dist uint64
	rib  string
}

type rib struct {
	peer *pb.Peer
	opt  bgp.MarshallingOption
	// The OPEN messages of the session, which say how each direction is encoded.
	sent, recv *bgp.BGPOpen
}

// monitor is the state of one BMP session.
type monitor struct {
	handler  speaker.Handler
	log      *slog.Logger
	router   netip.Addr
	name     string
	named    bool
	runs     string // The software, as the router describes it.
	entry    Router
	about    atomic.Pointer[speaker.About]
	unwanted atomic.Bool // The settings do not have it any more.
	// up holds the parameters learned from Peer Up, which apply to every RIB
	// view of that peer. A view becomes a peer when its first route arrives.
	up   map[ribKey]*rib
	ribs map[ribKey]*rib
	// refused holds views that went over a limit. They stay closed until the
	// router announces the peer again.
	refused map[ribKey]bool
	// vrfs holds the names of VRFs by distinguisher.
	vrfs     map[uint64]string
	inARow   int // Messages in a row that made no sense.
	problems uint
}

func newMonitor(r Router, addr netip.Addr, h speaker.Handler, log *slog.Logger) *monitor {
	name, named := r.Name, r.Name != "" && r.Prefix.IsSingleIP()
	if !named {
		name = addr.String()
	}
	m := &monitor{
		entry:   r,
		handler: h, log: log.With("router", addr.String()), router: addr, name: name, named: named,
		up: map[ribKey]*rib{}, ribs: map[ribKey]*rib{}, refused: map[ribKey]bool{}, vrfs: map[uint64]string{},
	}
	m.about.Store(r.about())
	return m
}

func (m *monitor) run(conn net.Conn, patience, idle time.Duration) {
	m.log.Info("BMP session opened")
	r := bufio.NewReaderSize(conn, readBuffer)
	var err error
	wait := patience // The first message has to follow the connection.
	for err == nil {
		err = m.next(conn, r, wait, patience)
		wait = idle
	}
	if errors.Is(err, io.EOF) {
		m.log.Info("BMP session closed")
	} else {
		m.log.Warn("BMP session failed", "error", err)
	}
	end := speaker.Broken
	if m.unwanted.Load() {
		end = speaker.Gone
	}
	for k := range m.ribs {
		m.down(k, "BMP session closed", end)
	}
}

// next handles one message. Only a stream that can no longer be followed is an
// error; a message that makes no sense is skipped, because ending the session
// would make the router send everything again, and then the same message.
func (m *monitor) next(conn net.Conn, r *bufio.Reader, wait, patience time.Duration) error {
	deadline := time.Time{}
	if wait > 0 {
		deadline = time.Now().Add(wait)
	}
	_ = conn.SetReadDeadline(deadline)
	if _, err := r.Peek(1); err != nil {
		return fmt.Errorf("wait for a message: %w", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(patience))
	hb := make([]byte, gobmp.BMP_HEADER_SIZE)
	if _, err := io.ReadFull(r, hb); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if hb[0] != gobmp.BMP_VERSION {
		return fmt.Errorf("unsupported BMP version %d", hb[0])
	}
	length := int(binary.BigEndian.Uint32(hb[1:5]))
	if length < gobmp.BMP_HEADER_SIZE || length > maxMessage {
		return fmt.Errorf("unacceptable BMP message length %d", length)
	}
	body := make([]byte, length-gobmp.BMP_HEADER_SIZE)
	if _, err := io.ReadFull(r, body); err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	if err := m.message(hb[5], body); errors.Is(err, io.EOF) {
		return err
	} else if err != nil {
		if m.inARow++; m.inARow > maxNonsense {
			return fmt.Errorf("too many messages that make no sense, the last one: %w", err)
		}
		m.complain("skipped a BMP message", "type", hb[5], "error", err)
		return nil
	}
	m.inARow = 0
	return nil
}

// complain logs the first problem, the second, the fourth and so on, so that a
// broken router cannot fill the disk with messages about itself.
func (m *monitor) complain(msg string, args ...any) {
	if m.problems++; bits.OnesCount(m.problems) == 1 {
		m.log.Warn(msg, append(args, "problems", m.problems)...)
	}
}

func (m *monitor) message(typ uint8, body []byte) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("parser panic: %v", p)
		}
	}()
	if typ == gobmp.BMP_MSG_INITIATION {
		m.initiation(body)
		return nil
	}
	if typ == gobmp.BMP_MSG_TERMINATION {
		return io.EOF
	}
	if len(body) < gobmp.BMP_PEER_HEADER_SIZE {
		return errors.New("BMP message is too short for a peer header")
	}
	var ph gobmp.BMPPeerHeader
	if err := ph.DecodeFromBytes(body[:gobmp.BMP_PEER_HEADER_SIZE]); err != nil {
		return fmt.Errorf("decode peer header: %w", err)
	}
	return m.peerMessage(typ, &ph, body[gobmp.BMP_PEER_HEADER_SIZE:])
}

func (m *monitor) initiation(body []byte) {
	for len(body) >= 4 {
		typ, n := binary.BigEndian.Uint16(body), int(binary.BigEndian.Uint16(body[2:]))
		if len(body) < 4+n {
			return
		}
		switch value := string(body[4 : 4+n]); {
		case typ == gobmp.BMP_INIT_TLV_TYPE_SYS_NAME && !m.named && n > 0:
			m.name = value
		case typ == gobmp.BMP_INIT_TLV_TYPE_SYS_DESCR:
			m.runs = bgpdecode.Printable(value, maxText)
		}
		body = body[4+n:]
	}
}

func (m *monitor) peerMessage(typ uint8, ph *gobmp.BMPPeerHeader, body []byte) error {
	key := ribKey{addr: ph.PeerAddress.Unmap(), dist: ph.PeerDistinguisher, rib: ribName(ph)}
	switch typ {
	case gobmp.BMP_MSG_PEER_UP_NOTIFICATION:
		return m.peerUp(key, ph, body)
	case gobmp.BMP_MSG_PEER_DOWN_NOTIFICATION:
		reason := "peer went down"
		if len(body) > 0 {
			reason = downReason(body[0], body[1:])
		}
		// Peer Down covers every view of the peer, whichever one carried it.
		for k := range m.up {
			if k.addr == key.addr && k.dist == key.dist {
				delete(m.up, k)
			}
		}
		for k := range m.ribs {
			if k.addr == key.addr && k.dist == key.dist {
				m.down(k, reason, speaker.Gone)
			}
		}
	case gobmp.BMP_MSG_ROUTE_MONITORING:
		return m.routes(key, ph, body)
	case gobmp.BMP_MSG_STATISTICS_REPORT:
		m.statistics(key, body)
	default: // Mirroring carries nothing we store.
	}
	return nil
}

func (m *monitor) down(k ribKey, reason string, end speaker.End) {
	if r := m.ribs[k]; r != nil {
		m.handler.PeerDown(r.peer, reason, end)
		delete(m.ribs, k)
	}
}

// relaxOpens prepares the two OPEN messages of a Peer Up body for parsing.
func relaxOpens(body []byte) {
	const addresses = 20 // Local address and both ports.
	if len(body) < addresses {
		return
	}
	body = body[addresses:]
	for range 2 {
		if len(body) < bgp.BGP_HEADER_LENGTH {
			return
		}
		n := int(binary.BigEndian.Uint16(body[16:]))
		if n < bgp.BGP_HEADER_LENGTH || n > len(body) {
			return
		}
		bgpdecode.RelaxOpen(body[bgp.BGP_HEADER_LENGTH:n])
		body = body[n:]
	}
}

func (m *monitor) peerUp(key ribKey, ph *gobmp.BMPPeerHeader, body []byte) error {
	delete(m.refused, key)
	if len(m.up) >= maxViews && m.up[key] == nil {
		m.full()
		return nil
	}
	msg := &gobmp.BMPMessage{PeerHeader: *ph}
	up := &gobmp.BMPPeerUpNotification{}
	relaxOpens(body)
	if err := up.ParseBody(msg, body); err != nil {
		return fmt.Errorf("decode Peer Up: %w", err)
	}
	sent, ok1 := up.SentOpenMsg.Body.(*bgp.BGPOpen)
	recv, ok2 := up.ReceivedOpenMsg.Body.(*bgp.BGPOpen)
	if !ok1 || !ok2 {
		return errors.New("BMP Peer Up does not carry two OPEN messages")
	}
	m.learnVRF(key, up.Info)
	r := &rib{opt: bgp.MarshallingOption{AddPath: addPath(sent, recv, ph.IsAdjRIBOut())}, sent: sent, recv: recv}
	r.peer = m.describe(key, ph)
	r.peer.LocalAsn = openASN(sent)
	if r.peer.GetLocalAsn() == 0 { // FRR leaves it out for the Loc-RIB.
		r.peer.LocalAsn = ph.PeerAS
	}
	r.peer.Families = families(sent, recv)
	r.peer.Description = description(up.Info)
	// A Peer Up for a peer that is already up means its session restarted.
	for k := range m.ribs {
		if k.addr == key.addr && k.dist == key.dist && k.rib == key.rib {
			m.down(k, "peer session restarted", speaker.Gone)
		}
	}
	m.up[key] = r
	m.open(key, r)
	return nil
}

// maxText bounds what a router says about itself or a neighbor.
const maxText = 200

// description returns what the configuration of the router says about a
// neighbor. FRRouting sends it as free text.
func description(info []gobmp.BMPInfoTLVInterface) string {
	for _, x := range info {
		if v, ok := x.(*gobmp.BMPInfoTLVString); ok && v.Type == gobmp.BMP_INIT_TLV_TYPE_STRING {
			return bgpdecode.Printable(v.Value, maxText)
		}
	}
	return ""
}

// maxVRFName is as long as the name of a VRF in a search can be.
const maxVRFName = 100

// learnVRF notes what the router calls a VRF. It says so with the Loc-RIB of
// the VRF (RFC 9069), and not again with the tables of the neighbors there.
func (m *monitor) learnVRF(key ribKey, info []gobmp.BMPInfoTLVInterface) {
	if key.dist == 0 {
		return
	}
	for _, x := range info {
		v, ok := x.(*gobmp.BMPInfoTLVString)
		if !ok || v.Type != gobmp.BMP_INIT_TLV_TYPE_VRF_TABLE_NAME {
			continue
		}
		// Quotation marks hold a search together.
		name := bgpdecode.Printable(strings.ReplaceAll(v.Value, `"`, ""), maxVRFName)
		if _, known := m.vrfs[key.dist]; known || len(m.vrfs) < maxViews {
			m.vrfs[key.dist] = name
		}
	}
}

func (m *monitor) full() {
	m.complain("router reports too many peers, ignoring the rest", "limit", maxViews)
}

// open announces a RIB view to the handler.
func (m *monitor) open(key ribKey, r *rib) {
	if len(m.ribs) >= maxViews && m.ribs[key] == nil {
		m.full()
		return
	}
	m.ribs[key] = r
	m.handler.PeerUp(r.peer)
}

func (m *monitor) describe(key ribKey, ph *gobmp.BMPPeerHeader) *pb.Peer {
	about := m.about.Load()
	p := &pb.Peer{
		Source: "bmp", Router: m.router.String(), RouterName: m.name, Address: key.addr.String(),
		Asn: ph.PeerAS, Rib: key.rib, Addresses: about.Addresses, Location: about.Location, Software: m.runs,
		SessionId: uint64(time.Now().UnixNano()),
	}
	if !key.addr.IsValid() || key.addr.IsUnspecified() {
		p.Address = p.GetRouter() // The Loc-RIB is the router's own.
	}
	if ph.PeerBGPID.IsValid() {
		p.BgpId = ph.PeerBGPID.String()
	}
	if key.dist != 0 {
		b := binary.BigEndian.AppendUint64(nil, key.dist)
		p.Distinguisher = bgpdecode.FormatRD(bgp.GetRouteDistinguisher(b))
		p.VrfName = m.vrfs[key.dist]
	}
	peerid.Assign(p)
	return p
}

// view returns the RIB a route belongs to, creating it from a sibling view
// when the router sent one Peer Up for several views.
func (m *monitor) view(key ribKey, ph *gobmp.BMPPeerHeader) *rib {
	if r := m.ribs[key]; r != nil {
		return r
	}
	r := &rib{peer: m.describe(key, ph)}
	for k, sib := range m.up {
		if k.addr == key.addr && k.dist == key.dist {
			// The Peer Up need not say that views of what the router sends follow.
			r.opt = bgp.MarshallingOption{AddPath: addPath(sib.sent, sib.recv, ph.IsAdjRIBOut())}
			r.peer.LocalAsn, r.peer.Families, r.peer.Description = sib.peer.GetLocalAsn(), sib.peer.GetFamilies(), sib.peer.GetDescription()
			break
		}
	}
	m.open(key, r)
	return r
}

func (m *monitor) routes(key ribKey, ph *gobmp.BMPPeerHeader, body []byte) error {
	if m.refused[key] {
		return nil
	}
	if len(m.ribs) >= maxViews && m.ribs[key] == nil {
		m.full()
		return nil
	}
	r := m.view(key, ph)
	h := &bgp.BGPHeader{}
	if err := h.DecodeFromBytes(body); err != nil {
		return fmt.Errorf("decode monitored header: %w", err)
	}
	if h.Type != bgp.BGP_MSG_UPDATE || int(h.Len) > len(body) {
		return errors.New("route monitoring does not carry a complete UPDATE")
	}
	opt := r.opt
	opt.Use2ByteAS = ph.PeerType != gobmp.BMP_PEER_TYPE_LOCAL_RIB && ph.Flags&gobmp.BMP_PEER_FLAG_TWO_AS != 0
	u, err := bgpdecode.Parse(h, body[bgpHeader:h.Len], &opt)
	if err != nil {
		// The router accepted this message, so drop it and keep the session.
		m.complain("skipped a monitored UPDATE that does not decode", "peer", key.addr, "error", err)
		return nil
	}
	if u.EndOfRib != "" {
		m.handler.EndOfRib(r.peer, u.EndOfRib)
		return nil
	}
	if len(u.Routes) == 0 {
		return nil
	}
	if err := m.handler.Update(r.peer, u.Attributes, u.Routes); err != nil {
		m.log.Error("peer dropped", "peer", key.addr, "error", err)
		m.down(key, err.Error(), speaker.Gone)
		if len(m.refused) >= maxViews {
			return errors.New("too many tables of the router are too large")
		}
		m.refused[key] = true
	}
	return nil
}

const locRIB = "loc-rib"

func ribName(ph *gobmp.BMPPeerHeader) string {
	switch {
	case ph.PeerType == gobmp.BMP_PEER_TYPE_LOCAL_RIB:
		return locRIB
	case ph.IsAdjRIBOut() && ph.IsPostPolicy():
		return "adj-out-post"
	case ph.IsAdjRIBOut():
		return "adj-out-pre"
	case ph.IsPostPolicy():
		return "adj-in-post"
	default:
		return "adj-in-pre"
	}
}

func downReason(code uint8, about []byte) string {
	switch code {
	case gobmp.BMP_PEER_DOWN_REASON_LOCAL_BGP_NOTIFICATION:
		return "router sent a notification" + notification(about)
	case gobmp.BMP_PEER_DOWN_REASON_LOCAL_NO_NOTIFICATION:
		return "router closed the session" + event(about)
	case gobmp.BMP_PEER_DOWN_REASON_REMOTE_BGP_NOTIFICATION:
		return "peer sent a notification" + notification(about)
	case gobmp.BMP_PEER_DOWN_REASON_REMOTE_NO_NOTIFICATION:
		return "peer closed the session"
	case gobmp.BMP_PEER_DOWN_REASON_PEER_DE_CONFIGURED:
		return "router stopped monitoring the peer"
	case gobmp.BMP_PEER_DOWN_REASON_TLV_FOLLOWS: // Of a Loc-RIB (RFC 9069).
		return "router closed this table"
	default:
		return fmt.Sprintf("peer went down (reason %d)", code)
	}
}

// notification explains the NOTIFICATION message in a Peer Down.
func notification(pdu []byte) string {
	if len(pdu) < bgpHeader+2 || pdu[bgpHeader-1] != bgp.BGP_MSG_NOTIFICATION {
		return ""
	}
	return ": " + bgpdecode.Notification(pdu[bgpHeader], pdu[bgpHeader+1], pdu[bgpHeader+2:])
}

// event explains what made the router end a session (RFC 4271, section 8.1).
func event(about []byte) string {
	if len(about) < 2 {
		return ""
	}
	switch n := binary.BigEndian.Uint16(about); n {
	case 0:
		return "" // Nothing that the standard knows.
	case 2:
		return ": somebody stopped it"
	case 8:
		return ": it was stopped automatically"
	case 10:
		return ": hold timer expired"
	case 18:
		return ": the TCP connection failed"
	default:
		return fmt.Sprintf(" (event %d)", n)
	}
}

func capabilities(o *bgp.BGPOpen) []bgp.ParameterCapabilityInterface {
	var out []bgp.ParameterCapabilityInterface
	for _, p := range o.OptParams {
		if c, ok := p.(*bgp.OptionParameterCapability); ok {
			out = append(out, c.Capability...)
		}
	}
	return out
}

func openASN(o *bgp.BGPOpen) uint32 {
	for _, c := range capabilities(o) {
		if v, ok := c.(*bgp.CapFourOctetASNumber); ok {
			return v.CapValue
		}
	}
	return uint32(o.MyAS)
}

func families(sent, recv *bgp.BGPOpen) []string {
	theirs := map[bgp.Family]bool{}
	for _, c := range capabilities(recv) {
		if v, ok := c.(*bgp.CapMultiProtocol); ok {
			theirs[v.CapValue] = true
		}
	}
	var out []string
	for _, c := range capabilities(sent) {
		if v, ok := c.(*bgp.CapMultiProtocol); ok && theirs[v.CapValue] {
			if name, ok := bgpdecode.FamilyName(v.CapValue); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

// addPath works out which families carry path identifiers. For Adj-RIB-In the
// monitored router is the receiver; for Adj-RIB-Out it is the sender.
func addPath(sent, recv *bgp.BGPOpen, out bool) map[bgp.Family]bgp.BGPAddPathMode {
	modes := func(o *bgp.BGPOpen) map[bgp.Family]bgp.BGPAddPathMode {
		m := map[bgp.Family]bgp.BGPAddPathMode{}
		for _, c := range capabilities(o) {
			if v, ok := c.(*bgp.CapAddPath); ok {
				for _, t := range v.Tuples {
					m[t.Family] = t.Mode
				}
			}
		}
		return m
	}
	local, remote := modes(sent), modes(recv)
	localNeed, remoteNeed := bgp.BGP_ADD_PATH_RECEIVE, bgp.BGP_ADD_PATH_SEND
	if out {
		localNeed, remoteNeed = remoteNeed, localNeed
	}
	res := map[bgp.Family]bgp.BGPAddPathMode{}
	for f, mode := range local {
		if mode&localNeed != 0 && remote[f]&remoteNeed != 0 {
			res[f] = bgp.BGP_ADD_PATH_RECEIVE
		}
	}
	return res
}
