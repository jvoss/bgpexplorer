package speaker

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/bits"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/peerid"
	"github.com/jvoss/bgpexplorer/internal/version"
)

const (
	openTimeout  = 60 * time.Second
	writeTimeout = 30 * time.Second
	readBuffer   = 256 << 10
	asTrans      = 23456
)

// ErrMaxPrefixes is returned by a handler to close a peer that sent too much.
var ErrMaxPrefixes = errors.New("maximum number of prefixes reached")

type session struct {
	neighbor Neighbor
	local    Config
	localAS  uint32
	addr     netip.Addr
	conn     *net.TCPConn
	handler  Handler
	log      *slog.Logger

	established atomic.Bool
	writeMu     sync.Mutex
	stopOnce    sync.Once
	stopped     chan struct{}
	done        chan struct{} // Closed once the session is over.
	stopReason  atomic.Value

	hold      time.Duration
	began     time.Time
	overLimit bool
	unwanted  atomic.Bool // The settings do not have it any more.
	malformed uint
	opt       bgp.MarshallingOption
	peer      *pb.Peer
	about     atomic.Pointer[About]
}

func newSession(cfg Config, n Neighbor, addr netip.Addr, conn *net.TCPConn, h Handler, log *slog.Logger) *session {
	localAS := n.LocalASN
	if localAS == 0 {
		localAS = cfg.ASN
	}
	s := &session{
		neighbor: n, local: cfg, localAS: localAS, addr: addr, conn: conn, handler: h,
		log: log.With("peer", addr.String(), "name", n.Name), stopped: make(chan struct{}), done: make(chan struct{}),
	}
	s.about.Store(n.about())
	return s
}

// refuse turns a connection away before it becomes a session.
func (s *session) refuse(why uint8) {
	s.notify(bgp.BGP_ERROR_CEASE, why, nil)
	_ = s.conn.Close()
}

// shutdown closes the session from another goroutine.
func (s *session) shutdown(reason string) {
	s.stopOnce.Do(func() {
		s.stopReason.Store(reason)
		close(s.stopped)
		// Sending can block on a peer that stopped reading, and callers hold
		// the speaker lock.
		go func() {
			s.notify(bgp.BGP_ERROR_CEASE, bgp.BGP_ERROR_SUB_ADMINISTRATIVE_SHUTDOWN, nil)
			_ = s.conn.Close()
		}()
	})
}

func (s *session) run() {
	defer func() { _ = s.conn.Close() }()
	r := bufio.NewReaderSize(s.conn, readBuffer)
	if err := s.handshake(r); err != nil {
		s.fail(err)
		s.log.Warn("session did not establish", "error", err)
		return
	}
	s.began = time.Now()
	s.established.Store(true)
	s.log.Info("session established", "asn", s.peer.GetAsn(), "families", s.peer.GetFamilies(), "hold_time", s.hold)
	about := s.about.Load()
	s.peer.Location, s.peer.Addresses = about.Location, about.Addresses
	s.handler.PeerUp(s.peer)

	keepaliveDone := make(chan struct{})
	go s.keepalive(keepaliveDone)
	err := s.receive(r)
	close(keepaliveDone)
	s.overLimit = errors.Is(err, ErrMaxPrefixes)
	s.fail(err)

	reason, end := err.Error(), Broken
	if s.overLimit || s.unwanted.Load() {
		end = Gone
	}
	if v, ok := s.stopReason.Load().(string); ok {
		reason = v
	}
	s.log.Warn("session closed", "reason", reason)
	s.handler.PeerDown(s.peer, reason, end)
}

// fail tells the peer why the session is ending, when there is a reason the
// protocol can express.
func (s *session) fail(err error) {
	var me *bgp.MessageError
	var ne net.Error
	switch {
	case errors.As(err, &me):
		s.notify(me.TypeCode, me.SubTypeCode, me.Data)
	case errors.Is(err, bgpdecode.ErrSessionReset):
		s.notify(bgp.BGP_ERROR_UPDATE_MESSAGE_ERROR, bgp.BGP_ERROR_SUB_MALFORMED_ATTRIBUTE_LIST, nil)
	case errors.Is(err, ErrMaxPrefixes):
		s.notify(bgp.BGP_ERROR_CEASE, bgp.BGP_ERROR_SUB_MAXIMUM_NUMBER_OF_PREFIXES_REACHED, nil)
	case errors.As(err, &ne) && ne.Timeout():
		s.notify(bgp.BGP_ERROR_HOLD_TIMER_EXPIRED, 0, nil)
	}
}

func (s *session) handshake(r *bufio.Reader) error {
	open, err := s.openMessage()
	if err != nil {
		return err
	}
	if err := s.send(open); err != nil {
		return err
	}
	if err := s.conn.SetReadDeadline(time.Now().Add(openTimeout)); err != nil {
		return fmt.Errorf("set deadline: %w", err)
	}
	h, body, err := readMessage(r, nil, bgp.BGP_MAX_MESSAGE_LENGTH)
	if err != nil {
		return err
	}
	msg, err := parseControl(h, body)
	if err != nil {
		return err
	}
	theirs, ok := msg.Body.(*bgp.BGPOpen)
	if !ok {
		return bgp.NewMessageError(bgp.BGP_ERROR_FSM_ERROR, 1, nil, "expected OPEN, got "+describe(msg))
	}
	if err := s.negotiate(theirs); err != nil {
		return err
	}
	if err := s.send(bgp.NewBGPKeepAliveMessage()); err != nil {
		return err
	}
	h, body, err = readMessage(r, body, bgp.BGP_MAX_MESSAGE_LENGTH)
	if err != nil {
		return err
	}
	if h.Type != bgp.BGP_MSG_KEEPALIVE {
		msg, err := parseControl(h, body)
		if err != nil {
			return err
		}
		return bgp.NewMessageError(bgp.BGP_ERROR_FSM_ERROR, 2, nil, "expected KEEPALIVE, got "+describe(msg))
	}
	return nil
}

func describe(m *bgp.BGPMessage) string {
	if n, ok := m.Body.(*bgp.BGPNotification); ok {
		return "a notification: " + bgpdecode.Notification(n.ErrorCode, n.ErrorSubcode, n.Data)
	}
	return fmt.Sprintf("message type %d", m.Header.Type)
}

func (s *session) openMessage() (*bgp.BGPMessage, error) {
	caps := make([]bgp.ParameterCapabilityInterface, 0, len(s.neighbor.Families)+7)
	addPath := make([]*bgp.CapAddPathTuple, 0, len(s.neighbor.Families))
	var nextHops []*bgp.CapExtendedNexthopTuple
	for _, f := range s.neighbor.Families {
		caps = append(caps, bgp.NewCapMultiProtocol(f))
		addPath = append(addPath, bgp.NewCapAddPathTuple(f, bgp.BGP_ADD_PATH_RECEIVE))
		if f == bgp.RF_IPv4_UC || f == bgp.RF_IPv4_MPLS || f == bgp.RF_IPv4_VPN {
			nextHops = append(nextHops, bgp.NewCapExtendedNexthopTuple(f, bgp.AFI_IP6))
		}
	}
	if len(nextHops) > 0 {
		// IPv4 over IPv6 (RFC 8950). A router that does not hear it may name
		// itself as the next hop, or keep the route back.
		caps = append(caps, bgp.NewCapExtendedNexthop(nextHops))
	}
	caps = append(caps,
		bgp.NewCapFourOctetASNumber(s.localAS),
		bgp.NewCapRouteRefresh(),
		bgp.NewCapExtendedMessage(),
		// No families listed: this only says that End-of-RIB is understood.
		bgp.NewCapGracefulRestart(false, false, 0, nil),
		bgp.NewCapSoftwareVersion("bgpexplorer/"+version.Version),
	)
	if s.neighbor.AddPath {
		caps = append(caps, bgp.NewCapAddPath(addPath))
	}
	as2 := uint16(asTrans)
	if s.localAS <= 0xffff {
		as2 = uint16(s.localAS)
	}
	hold := uint16(s.neighbor.holdTime() / time.Second) //nolint:gosec // validated configuration
	m, err := bgp.NewBGPOpenMessage(as2, hold, s.local.RouterID,
		[]bgp.OptionParameterInterface{bgp.NewOptionParameterCapability(caps)})
	if err != nil {
		return nil, fmt.Errorf("build OPEN: %w", err)
	}
	return m, nil
}

// remoteCaps is what we need from the peer's OPEN.
type remoteCaps struct {
	asn      uint32
	families []bgp.Family
	addPath  map[bgp.Family]bool
	as4, ext bool
	host     string // From the hostname capability.
}

func parseOpen(o *bgp.BGPOpen) remoteCaps {
	rc := remoteCaps{asn: uint32(o.MyAS), addPath: map[bgp.Family]bool{}}
	multiprotocol := false
	for _, p := range o.OptParams {
		oc, ok := p.(*bgp.OptionParameterCapability)
		if !ok {
			continue
		}
		for _, c := range oc.Capability {
			switch v := c.(type) {
			case *bgp.CapMultiProtocol:
				multiprotocol = true
				rc.families = append(rc.families, v.CapValue)
			case *bgp.CapFourOctetASNumber:
				rc.asn, rc.as4 = v.CapValue, true
			case *bgp.CapExtendedMessage:
				rc.ext = true
			case *bgp.CapFQDN:
				rc.host = hostname(v)
			case *bgp.CapAddPath:
				for _, t := range v.Tuples {
					rc.addPath[t.Family] = t.Mode&bgp.BGP_ADD_PATH_SEND != 0
				}
			}
		}
	}
	if !multiprotocol {
		rc.families = []bgp.Family{bgp.RF_IPv4_UC}
	}
	return rc
}

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)

// hostname returns the name from the hostname capability, unless it is one
// that several routers would share.
func hostname(c *bgp.CapFQDN) string {
	switch h := c.HostName; {
	case !hostPattern.MatchString(h), strings.EqualFold(h, "localhost"), strings.EqualFold(h, "router"):
		return ""
	default:
		return h
	}
}

func (s *session) negotiate(o *bgp.BGPOpen) error {
	const code = bgp.BGP_ERROR_OPEN_MESSAGE_ERROR
	if o.Version != 4 {
		return bgp.NewMessageError(code, bgp.BGP_ERROR_SUB_UNSUPPORTED_VERSION_NUMBER, []byte{0, 4}, "unsupported BGP version")
	}
	rc := parseOpen(o)
	if rc.asn == 0 || (s.neighbor.ASN != 0 && rc.asn != s.neighbor.ASN) {
		return bgp.NewMessageError(code, bgp.BGP_ERROR_SUB_BAD_PEER_AS, nil,
			fmt.Sprintf("peer ASN is %d, expected %d", rc.asn, s.neighbor.ASN))
	}
	if !o.ID.IsValid() || o.ID.IsUnspecified() || (rc.asn == s.localAS && o.ID == s.local.RouterID) {
		return bgp.NewMessageError(code, bgp.BGP_ERROR_SUB_BAD_BGP_IDENTIFIER, nil, "unacceptable BGP identifier "+o.ID.String())
	}
	offered := time.Duration(o.HoldTime) * time.Second
	if offered != 0 && offered < minHoldTime {
		return bgp.NewMessageError(code, bgp.BGP_ERROR_SUB_UNACCEPTABLE_HOLD_TIME, nil, "unacceptable hold time")
	}
	s.hold = min(offered, s.neighbor.holdTime())

	s.opt = bgp.MarshallingOption{
		AddPath: map[bgp.Family]bgp.BGPAddPathMode{}, Use2ByteAS: !rc.as4, ExtendedMessage: rc.ext,
	}
	var names []string
	for _, f := range s.neighbor.Families {
		if !slices.Contains(rc.families, f) {
			continue
		}
		name, _ := bgpdecode.FamilyName(f)
		names = append(names, name)
		if s.neighbor.AddPath && rc.addPath[f] {
			s.opt.AddPath[f] = bgp.BGP_ADD_PATH_RECEIVE
		}
	}
	if len(names) == 0 {
		return bgp.NewMessageError(code, bgp.BGP_ERROR_SUB_UNSUPPORTED_CAPABILITY, nil, "no address family in common")
	}
	// A range has no name of its own. Its routers can introduce themselves.
	name := cmp.Or(rc.host, s.addr.String())
	if s.neighbor.Name != "" && s.neighbor.Prefix.IsSingleIP() {
		name = s.neighbor.Name
	}
	s.peer = &pb.Peer{
		Source: "bgp", Router: s.addr.String(), RouterName: name, Address: s.addr.String(),
		Asn: rc.asn, BgpId: o.ID.String(), Rib: "adj-in-pre", LocalAsn: s.localAS, Families: names,
		SessionId: uint64(time.Now().UnixNano()),
	}
	peerid.Assign(s.peer)
	return nil
}

func (s *session) keepalive(done <-chan struct{}) {
	if s.hold == 0 {
		return
	}
	t := time.NewTicker(s.hold / 3)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if err := s.send(bgp.NewBGPKeepAliveMessage()); err != nil {
				_ = s.conn.Close() // Unblocks the reader, which reports the loss.
				return
			}
		}
	}
}

func (s *session) receive(r *bufio.Reader) error {
	maxLen := bgp.BGP_MAX_MESSAGE_LENGTH
	if s.opt.ExtendedMessage {
		maxLen = bgp.BGP_MAX_EXTENDED_MESSAGE_LENGTH
	}
	var body []byte
	for {
		deadline := time.Time{}
		if s.hold > 0 {
			deadline = time.Now().Add(s.hold)
		}
		if err := s.conn.SetReadDeadline(deadline); err != nil {
			return fmt.Errorf("set deadline: %w", err)
		}
		var h *bgp.BGPHeader
		var err error
		// The decoder copies what it keeps, so the buffer is safe to reuse.
		if h, body, err = readMessage(r, body, maxLen); err != nil {
			return err
		}
		switch h.Type {
		case bgp.BGP_MSG_KEEPALIVE:
		case bgp.BGP_MSG_UPDATE:
			if err := s.update(h, body); err != nil {
				return err
			}
		case bgp.BGP_MSG_ROUTE_REFRESH: // We advertise nothing, so there is nothing to resend.
		default:
			msg, err := parseControl(h, body)
			if err != nil {
				return err
			}
			if _, ok := msg.Body.(*bgp.BGPNotification); ok {
				return errors.New("peer sent " + describe(msg))
			}
			return bgp.NewMessageError(bgp.BGP_ERROR_FSM_ERROR, 3, nil, "unexpected "+describe(msg))
		}
	}
}

func (s *session) update(h *bgp.BGPHeader, body []byte) error {
	u, err := bgpdecode.Parse(h, body, &s.opt)
	if err != nil {
		return fmt.Errorf("decode UPDATE: %w", err)
	}
	if u.Malformed != "" {
		// The first, the second, the fourth and so on, to spare the log.
		if s.malformed++; bits.OnesCount(s.malformed) == 1 {
			s.log.Warn("malformed UPDATE treated as withdraw", "error", u.Malformed, "routes", len(u.Routes), "count", s.malformed)
		}
	}
	if u.EndOfRib != "" {
		s.handler.EndOfRib(s.peer, u.EndOfRib)
		return nil
	}
	if len(u.Routes) == 0 {
		return nil
	}
	if err := s.handler.Update(s.peer, u.Attributes, u.Routes); err != nil {
		return fmt.Errorf("handle UPDATE: %w", err)
	}
	return nil
}

func (s *session) send(m *bgp.BGPMessage) error {
	b, err := m.Serialize()
	if err != nil {
		return fmt.Errorf("serialize message: %w", err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return fmt.Errorf("set deadline: %w", err)
	}
	if _, err := s.conn.Write(b); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

func (s *session) notify(code, sub uint8, data []byte) {
	if err := s.send(bgp.NewBGPNotificationMessage(code, sub, data)); err != nil {
		s.log.Debug("could not send notification", "error", err)
	}
}

func parseControl(h *bgp.BGPHeader, body []byte) (m *bgp.BGPMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			m, err = nil, fmt.Errorf("parser panic: %v", r)
		}
	}()
	if h.Type == bgp.BGP_MSG_OPEN {
		bgpdecode.RelaxOpen(body)
	}
	m, err = bgp.ParseBGPBody(h, body)
	if err != nil {
		return nil, fmt.Errorf("parse message: %w", err)
	}
	return m, nil
}

// readMessage reads one framed message into buf, growing it when needed.
func readMessage(r io.Reader, buf []byte, maxLen int) (*bgp.BGPHeader, []byte, error) {
	var hb [bgp.BGP_HEADER_LENGTH]byte
	if _, err := io.ReadFull(r, hb[:]); err != nil {
		return nil, buf, fmt.Errorf("read header: %w", err)
	}
	h := &bgp.BGPHeader{}
	if err := h.DecodeFromBytes(hb[:]); err != nil {
		return nil, buf, fmt.Errorf("decode header: %w", err)
	}
	if int(h.Len) > maxLen {
		return nil, buf, bgp.NewMessageError(bgp.BGP_ERROR_MESSAGE_HEADER_ERROR, bgp.BGP_ERROR_SUB_BAD_MESSAGE_LENGTH,
			hb[16:18], fmt.Sprintf("message length %d exceeds %d", h.Len, maxLen))
	}
	n := int(h.Len) - bgp.BGP_HEADER_LENGTH
	if cap(buf) < n {
		buf = make([]byte, max(n, bgp.BGP_MAX_MESSAGE_LENGTH))
	}
	buf = buf[:n]
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, buf, fmt.Errorf("read body: %w", err)
	}
	return h, buf, nil
}

func addressStrings(as []netip.Addr) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.String()
	}
	return out
}
