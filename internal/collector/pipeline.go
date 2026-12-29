// Package collector turns session activity into numbered batches, spools them
// to disk and ships them to the server.
package collector

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cespare/xxhash/v2"
	"google.golang.org/protobuf/proto"

	"github.com/jvoss/bgpexplorer/internal/bmp"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

const (
	maxBatchRoutes = 20000
	// maxBatchBytes keeps a batch far below what the server accepts. Attributes
	// grow when they are written as text.
	maxBatchBytes = MaxMessageSize / 4
	flushInterval = 500 * time.Millisecond
	// A write costs the database much the same for one change as for thousands.
	// So the first change after a quiet time goes at once, and those that follow
	// collect. While more than fewWaiting batches are not stored yet they collect
	// for longer, or slow storage would fall behind more and more.
	collect    = 5 * time.Second
	fewWaiting = 1
	maxCollect = 10 * time.Second
	// routerTables is how many times max_prefixes one router may send in all
	// its tables together.
	routerTables = 4
	maxName      = 255
	flapWindow   = time.Minute
	heldPeriod   = 10 * time.Second
	// DefaultFlapLimit is how often one route may change per minute before
	// its changes are summed up.
	DefaultFlapLimit = 30
)

// sizesEvery is how often a collector reports the size of its tables.
const sizesEvery = 30 * time.Second

// Sink stores a finished batch. It may block to apply backpressure.
type Sink interface {
	Put(b *pb.Batch) error
	// Pending returns how many batches are not stored yet.
	Pending() int
}

// ribState remembers what each peer currently announces, as a hash of the
// route key mapped to a hash of its content. That is enough to drop repeats
// (route refreshes, session resyncs) and unknown withdrawals at about 40 bytes
// per route, where a full RIB would need hundreds.
type ribState struct {
	mu      sync.Mutex
	session uint64
	closed  bool
	routes  map[uint64]uint64
	total   *atomic.Int64 // Routes in all tables of the router.

	// Apart from the rest, because a session that waits for a full spool keeps mu.
	sizesMu sync.Mutex
	sizes   map[string]uint64 // Routes by family.
	arrived map[string]bool   // Families whose table is complete.
	counted []*pb.RouterCount // By the router, since the last report.

	// A route that changes all the time would fill history by itself. After
	// flapLimit changes in a minute only its latest state is recorded, every
	// heldPeriod, until it calms down.
	recent   map[uint64]int
	window   time.Time
	held     map[uint64]heldRoute
	released time.Time
	peer     *pb.Peer
}

type heldRoute struct {
	route *pb.Route
	attrs *pb.Attributes
}

// Pipeline implements speaker.Handler.
type Pipeline struct {
	sink        Sink
	log         *slog.Logger
	bootID      uint64
	maxPrefixes int
	flapLimit   int
	heldPeriod  time.Duration
	metrics     *Metrics

	ribsMu sync.RWMutex
	ribs   map[string]*ribState
	totals map[string]*atomic.Int64 // By source and router.

	mu      sync.Mutex
	batch   *pb.Batch
	peers   map[string]uint32
	attrs   map[uint64]uint32
	nextSeq uint64
	lastTS  uint64
	size    int
	floor   uint64 // No session may start before.
	muted   atomic.Bool
}

var (
	_ speaker.Handler = (*Pipeline)(nil)
	_ bmp.Counter     = (*Pipeline)(nil)
)

// NewPipeline returns a pipeline. maxPrefixes of zero means no limit.
func NewPipeline(sink Sink, bootID uint64, maxPrefixes int, m *Metrics, log *slog.Logger) *Pipeline {
	p := &Pipeline{
		sink: sink, log: log, bootID: bootID, maxPrefixes: maxPrefixes, metrics: m, flapLimit: DefaultFlapLimit, heldPeriod: heldPeriod,
		ribs: map[string]*ribState{}, totals: map[string]*atomic.Int64{},
	}
	p.reset()
	return p
}

// StartAt sets the earliest time to give to anything, for a clock that is behind
// what the collector said before. Newer news must never look older.
func (p *Pipeline) StartAt(t uint64) { p.lastTS, p.floor = t, t }

// clean makes text from a router fit for storage.
func clean(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "?")))
	for len(s) > maxName {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

// SetDamping changes when changes of an unstable route are summed up, and how
// often its state is then recorded. A limit below zero records everything.
func (p *Pipeline) SetDamping(limit int, period time.Duration) {
	p.flapLimit, p.heldPeriod = limit, period
}

// Run flushes partial batches periodically until stop closes, then once more.
func (p *Pipeline) Run(stop <-chan struct{}) {
	t := time.NewTicker(flushInterval)
	defer t.Stop()
	var reported, flushed time.Time
	for {
		select {
		case <-stop:
			p.Flush()
			return
		case now := <-t.C:
			p.release(now)
			if now.Sub(reported) >= sizesEvery {
				reported = now
				p.ReportSizes()
			}
			wait := collect
			if p.sink.Pending() > fewWaiting {
				wait = maxCollect
			}
			if now.Sub(flushed) >= wait && p.flush() {
				flushed = now
			}
		}
	}
}

// ReportSizes tells the server how large every table is, so that it does not
// have to count them.
func (p *Pipeline) ReportSizes() {
	all := &pb.TableSizes{}
	p.ribsMu.RLock()
	for id, rib := range p.ribs {
		all.Sizes = append(all.Sizes, rib.tables(id)...)
		if counts := rib.takeCounts(); len(counts) > 0 {
			all.Counts = append(all.Counts, &pb.RouterCounts{PeerId: id, Counts: counts})
		}
	}
	p.ribsMu.RUnlock()
	p.control(&pb.Control{Body: &pb.Control_TableSizes{TableSizes: all}})
}

func (s *ribState) tables(id string) []*pb.TableSize {
	s.sizesMu.Lock()
	defer s.sizesMu.Unlock()
	out := make([]*pb.TableSize, 0, 1+len(s.sizes))
	out = append(out, &pb.TableSize{PeerId: id})
	for family, n := range s.sizes {
		out = append(out, &pb.TableSize{PeerId: id, Family: family, Routes: n})
	}
	return out
}

// Flush ships whatever is pending.
func (p *Pipeline) Flush() { p.flush() }

// flush says whether anything was pending.
func (p *Pipeline) flush() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.flushLocked()
}

// PeerUp starts a fresh view of a peer.
func (p *Pipeline) PeerUp(peer *pb.Peer) {
	peer.RouterName = cmp.Or(clean(peer.GetRouterName()), peer.GetRouter())
	if peer.GetSessionId() < p.floor {
		p.mu.Lock()
		peer.SessionId = p.tick()
		p.mu.Unlock()
	}
	p.ribsMu.Lock()
	router := peer.GetSource() + "|" + peer.GetRouter()
	total := p.totals[router]
	if total == nil {
		total = &atomic.Int64{}
		p.totals[router] = total
	}
	old := p.ribs[peer.GetId()]
	p.ribs[peer.GetId()] = &ribState{routes: map[uint64]uint64{}, sizes: map[string]uint64{}, arrived: map[string]bool{}, total: total, session: peer.GetSessionId(), peer: peer, released: time.Now()}
	p.ribsMu.Unlock()
	p.metrics.peers.Inc()
	if old != nil { // Its connection has not noticed yet that it is dead.
		p.discard(old)
	}
	p.control(&pb.Control{Body: &pb.Control_PeerUp{PeerUp: &pb.PeerUp{Peer: peer}}})
}

// Describe passes on what changed about a router whose sessions stay up.
func (p *Pipeline) Describe(source, router string, about speaker.About) {
	p.control(&pb.Control{Body: &pb.Control_RouterInfo{RouterInfo: &pb.RouterInfo{
		Source: source, Router: router, Location: about.Location, Addresses: about.Addresses,
	}}})
}

// PeerDown discards a peer's state. The server withdraws its routes.
func (p *Pipeline) PeerDown(peer *pb.Peer, reason string, _ speaker.End) {
	p.ribsMu.Lock()
	rib := p.ribs[peer.GetId()]
	if rib == nil || rib.session != peer.GetSessionId() {
		p.ribsMu.Unlock()
		return // A newer session has taken over.
	}
	delete(p.ribs, peer.GetId())
	p.ribsMu.Unlock()
	p.discard(rib)
	p.control(&pb.Control{Body: &pb.Control_PeerDown{PeerDown: &pb.PeerDown{Peer: peer, Reason: clean(reason)}}})
}

// Counts notes what a router counted for one of its tables, next to what is
// here at the same moment. The next report has the latest.
func (p *Pipeline) Counts(peer *pb.Peer, counts []*pb.RouterCount) {
	rib := p.rib(peer)
	if rib == nil {
		return
	}
	rib.sizesMu.Lock()
	defer rib.sizesMu.Unlock()
	for _, c := range counts {
		if c.GetKind() == "table" {
			c.Held = rib.comparable(peer, c.GetFamily())
		}
	}
	rib.counted = counts
}

// comparable returns how many routes of a family are here, or of all without
// one. It returns nothing while they still arrive, or if the router does not
// send all of them: then a difference means nothing.
func (s *ribState) comparable(peer *pb.Peer, family string) *uint64 {
	var n uint64
	if family != "" {
		n = s.sizes[family]
		if !s.arrived[family] {
			return nil
		}
		return &n
	}
	for _, f := range peer.GetFamilies() {
		if !s.arrived[f] {
			return nil
		}
	}
	for _, x := range s.sizes {
		n += x
	}
	if len(peer.GetFamilies()) == 0 {
		return nil
	}
	return &n
}

func (s *ribState) takeCounts() []*pb.RouterCount {
	s.sizesMu.Lock()
	defer s.sizesMu.Unlock()
	counts := s.counted
	s.counted = nil
	return counts
}

func (p *Pipeline) discard(rib *ribState) {
	rib.mu.Lock()
	defer rib.mu.Unlock()
	rib.closed = true
	p.metrics.routes.Sub(float64(len(rib.routes)))
	rib.total.Add(-int64(len(rib.routes)))
	p.metrics.peers.Dec()
}

// rib finds the state of a session, or nil when a newer one replaced it.
func (p *Pipeline) rib(peer *pb.Peer) *ribState {
	p.ribsMu.RLock()
	defer p.ribsMu.RUnlock()
	if rib := p.ribs[peer.GetId()]; rib != nil && rib.session == peer.GetSessionId() {
		return rib
	}
	return nil
}

// EndOfRib marks the initial table of a family as complete.
func (p *Pipeline) EndOfRib(peer *pb.Peer, family string) {
	rib := p.rib(peer)
	if rib == nil {
		return
	}
	rib.sizesMu.Lock()
	rib.arrived[family] = true
	rib.sizesMu.Unlock()
	// The size first: a table that is complete must not look empty.
	p.control(&pb.Control{Body: &pb.Control_TableSizes{TableSizes: &pb.TableSizes{Sizes: rib.tables(peer.GetId())}}})
	p.control(&pb.Control{Body: &pb.Control_EndOfRib{EndOfRib: &pb.EndOfRib{Peer: peer, Family: family}}})
}

// Update records route changes, dropping those that change nothing.
func (p *Pipeline) Update(peer *pb.Peer, attrs *pb.Attributes, routes []*pb.Route) error {
	rib := p.rib(peer)
	if rib == nil {
		return fmt.Errorf("peer %s has no current session", peer.GetAddress())
	}
	// The lock is held until the changes are queued, so that they cannot be
	// overtaken by the end of the session.
	rib.mu.Lock()
	defer rib.mu.Unlock()
	if rib.closed {
		return fmt.Errorf("peer %s has no current session", peer.GetAddress())
	}
	if now := time.Now(); now.Sub(rib.window) > flapWindow {
		rib.window, rib.recent = now, nil
	}
	before := len(rib.routes)
	changed := routes[:0:0]
	for _, r := range routes {
		key := routeKey(r)
		if p.flapLimit >= 0 && rib.recent[key] >= p.flapLimit {
			if rib.held == nil {
				rib.held = map[uint64]heldRoute{}
			}
			rib.held[key] = heldRoute{r, attrs}
			p.metrics.damped.Inc()
			continue
		}
		delete(rib.held, key) // This one is newer.
		if rib.apply(key, r, attrs) {
			changed = append(changed, r)
		}
	}
	after := len(rib.routes)
	p.metrics.routes.Add(float64(after - before))
	total := rib.total.Add(int64(after - before))
	p.metrics.received.Add(float64(len(routes)))
	if len(changed) > 0 {
		p.metrics.changed.Add(float64(len(changed)))
		p.append(peer, attrs, changed)
	}
	if p.maxPrefixes > 0 && after > p.maxPrefixes {
		return fmt.Errorf("%w: %d", speaker.ErrMaxPrefixes, after)
	}
	if limit := routerTables * int64(p.maxPrefixes); limit > 0 && total > limit && after > before {
		return fmt.Errorf("%w: the router sent %d in all its tables", speaker.ErrMaxPrefixes, total)
	}
	return nil
}

// apply updates the state and reports whether the route changed.
func (s *ribState) apply(key uint64, r *pb.Route, attrs *pb.Attributes) bool {
	old, known := s.routes[key]
	if r.GetWithdrawn() {
		if !known {
			return false
		}
		delete(s.routes, key)
		s.count(r.GetFamily(), false)
	} else {
		content := contentHash(r, attrs)
		if known && old == content {
			return false
		}
		s.routes[key] = content
		if !known {
			s.count(r.GetFamily(), true)
		}
	}
	if known { // First announcements do not count, or every table transfer would.
		if s.recent == nil {
			s.recent = map[uint64]int{}
		}
		s.recent[key]++
	}
	return true
}

func (s *ribState) count(family string, more bool) {
	s.sizesMu.Lock()
	defer s.sizesMu.Unlock()
	if more {
		s.sizes[family]++
	} else if s.sizes[family]--; s.sizes[family] == 0 {
		delete(s.sizes, family)
	}
}

// release records the latest state of routes that change too often.
func (p *Pipeline) release(now time.Time) {
	p.ribsMu.RLock()
	ribs := slices.Collect(maps.Values(p.ribs))
	p.ribsMu.RUnlock()
	for _, rib := range ribs {
		p.releaseRib(rib, now)
	}
}

func (p *Pipeline) releaseRib(rib *ribState, now time.Time) {
	// A session that waits for a full spool holds its lock. Others go on.
	if !rib.mu.TryLock() {
		return
	}
	defer rib.mu.Unlock()
	if rib.closed || len(rib.held) == 0 || now.Sub(rib.released) < p.heldPeriod {
		return
	}
	rib.released = now
	before := len(rib.routes)
	for key, h := range rib.held {
		if rib.apply(key, h.route, h.attrs) {
			p.metrics.changed.Inc()
			p.append(rib.peer, h.attrs, []*pb.Route{h.route})
		}
	}
	rib.held = nil
	p.metrics.routes.Add(float64(len(rib.routes) - before))
	rib.total.Add(int64(len(rib.routes) - before))
}

func routeKey(r *pb.Route) uint64 {
	var d xxhash.Digest
	d.Reset()
	_, _ = d.WriteString(r.GetFamily())
	_, _ = d.WriteString("|")
	_, _ = d.WriteString(r.GetRd())
	_, _ = d.WriteString("|")
	_, _ = d.WriteString(r.GetNlri())
	_, _ = d.Write(binary.BigEndian.AppendUint32(nil, r.GetPathId()))
	return d.Sum64()
}

func contentHash(r *pb.Route, a *pb.Attributes) uint64 {
	h := a.GetHash()
	for _, l := range r.GetLabels() {
		h = (h ^ uint64(l)) * 0x100000001b3
	}
	if e := r.GetEvpn(); e != nil {
		h ^= xxhash.Sum64String(e.GetEsi() + "|" + e.GetGateway())
	}
	return h
}

// Mute ignores everything from now on. It never waits. What is pending still
// goes with the next Flush.
func (p *Pipeline) Mute() { p.muted.Store(true) }

func (p *Pipeline) append(peer *pb.Peer, attrs *pb.Attributes, routes []*pb.Route) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.muted.Load() {
		return
	}
	if len(p.batch.GetRoutes())+len(routes) > maxBatchRoutes || p.size > maxBatchBytes {
		p.flushLocked()
	}
	pi, ok := p.peers[peer.GetId()]
	if !ok {
		pi = uint32(len(p.batch.GetPeers())) //nolint:gosec // bounded by batch size
		p.batch.Peers = append(p.batch.Peers, peer)
		p.peers[peer.GetId()] = pi
		p.size += proto.Size(peer)
	}
	var ai uint32
	if attrs != nil {
		if ai, ok = p.attrs[attrs.GetHash()]; !ok {
			ai = uint32(len(p.batch.GetAttributes())) //nolint:gosec // bounded by batch size
			p.batch.Attributes = append(p.batch.Attributes, attrs)
			p.attrs[attrs.GetHash()] = ai
			p.size += proto.Size(attrs)
		}
	}
	for _, r := range routes {
		r.Peer, r.Seq = pi, p.tick()
		p.size += 100 + len(r.GetNlri()) + len(r.GetRd()) + 4*len(r.GetLabels())
		if r.GetEvpn() != nil {
			p.size += 100
		}
		if !r.GetWithdrawn() {
			r.Attributes = ai
		}
	}
	p.batch.Routes = append(p.batch.Routes, routes...)
}

func (p *Pipeline) control(c *pb.Control) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.muted.Load() {
		return
	}
	c.Seq = p.tick()
	p.batch.Controls = append(p.batch.Controls, c)
	// Routes apply before controls, so nothing may follow a control.
	p.flushLocked()
}

// tick returns the current time in nanoseconds, forced to increase. It counts
// whole microseconds, because digits below that are noise that does not
// compress.
func (p *Pipeline) tick() uint64 {
	const step = uint64(time.Microsecond)
	now := uint64(time.Now().UnixNano()) / step * step
	p.lastTS = max(now, p.lastTS+step)
	return p.lastTS
}

func (p *Pipeline) reset() {
	p.nextSeq++
	p.size = 0
	p.batch = &pb.Batch{BootId: p.bootID, Seq: p.nextSeq}
	p.peers = map[string]uint32{}
	p.attrs = map[uint64]uint32{}
}

func (p *Pipeline) flushLocked() bool {
	if len(p.batch.GetRoutes()) == 0 && len(p.batch.GetControls()) == 0 {
		return false
	}
	if err := p.sink.Put(p.batch); err != nil {
		// Losing a batch silently would leave the database wrong for as long
		// as those routes stay stable, so this must be loud.
		p.metrics.lost.Add(float64(len(p.batch.GetRoutes())))
		p.log.Error("batch lost: could not write to spool", "error", err, "routes", len(p.batch.GetRoutes()),
			"bytes", proto.Size(p.batch))
	}
	p.reset()
	return true
}
