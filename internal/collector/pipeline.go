// Package collector turns session activity into numbered batches, spools them
// to disk and ships them to the server.
package collector

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cespare/xxhash/v2"
	"google.golang.org/protobuf/proto"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

const (
	maxBatchRoutes = 20000
	flushInterval  = 500 * time.Millisecond
)

// Sink stores a finished batch. It may block to apply backpressure.
type Sink interface {
	Put(b *pb.Batch) error
}

// ribState remembers what each peer currently announces, as a hash of the
// route key mapped to a hash of its content. That is enough to drop repeats
// (route refreshes, session resyncs) and unknown withdrawals at about 40 bytes
// per route, where a full RIB would need hundreds.
type ribState struct {
	mu     sync.Mutex
	routes map[uint64]uint64
}

// Pipeline implements speaker.Handler.
type Pipeline struct {
	sink        Sink
	log         *slog.Logger
	bootID      uint64
	maxPrefixes int
	metrics     *Metrics

	ribsMu sync.RWMutex
	ribs   map[string]*ribState

	mu      sync.Mutex
	batch   *pb.Batch
	peers   map[string]uint32
	attrs   map[uint64]uint32
	nextSeq uint64
	lastTS  uint64
	muted   bool
}

var _ speaker.Handler = (*Pipeline)(nil)

// NewPipeline returns a pipeline. maxPrefixes of zero means no limit.
func NewPipeline(sink Sink, bootID uint64, maxPrefixes int, m *Metrics, log *slog.Logger) *Pipeline {
	p := &Pipeline{
		sink: sink, log: log, bootID: bootID, maxPrefixes: maxPrefixes, metrics: m,
		ribs: map[string]*ribState{},
	}
	p.reset()
	return p
}

// Run flushes partial batches periodically until stop closes, then once more.
func (p *Pipeline) Run(stop <-chan struct{}) {
	t := time.NewTicker(flushInterval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			p.Flush()
			return
		case <-t.C:
			p.Flush()
		}
	}
}

// Flush ships whatever is pending.
func (p *Pipeline) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushLocked()
}

// PeerUp starts a fresh view of a peer.
func (p *Pipeline) PeerUp(peer *pb.Peer) {
	p.ribsMu.Lock()
	p.ribs[peer.GetId()] = &ribState{routes: map[uint64]uint64{}}
	p.ribsMu.Unlock()
	p.metrics.peers.Inc()
	p.control(&pb.Control{Body: &pb.Control_PeerUp{PeerUp: &pb.PeerUp{Peer: peer}}})
}

// PeerDown discards a peer's state. The server withdraws its routes.
func (p *Pipeline) PeerDown(peer *pb.Peer, reason string) {
	p.ribsMu.Lock()
	if rib := p.ribs[peer.GetId()]; rib != nil {
		p.metrics.routes.Sub(float64(len(rib.routes)))
	}
	delete(p.ribs, peer.GetId())
	p.ribsMu.Unlock()
	p.metrics.peers.Dec()
	p.control(&pb.Control{Body: &pb.Control_PeerDown{PeerDown: &pb.PeerDown{Peer: peer, Reason: reason}}})
}

// EndOfRib marks the initial table of a family as complete.
func (p *Pipeline) EndOfRib(peer *pb.Peer, family string) {
	p.control(&pb.Control{Body: &pb.Control_EndOfRib{EndOfRib: &pb.EndOfRib{Peer: peer, Family: family}}})
}

// Update records route changes, dropping those that change nothing.
func (p *Pipeline) Update(peer *pb.Peer, attrs *pb.Attributes, routes []*pb.Route) error {
	p.ribsMu.RLock()
	rib := p.ribs[peer.GetId()]
	p.ribsMu.RUnlock()
	if rib == nil {
		return fmt.Errorf("peer %s is not up", peer.GetAddress())
	}
	rib.mu.Lock()
	before := len(rib.routes)
	changed := routes[:0]
	for _, r := range routes {
		key := routeKey(r)
		if r.GetWithdrawn() {
			if _, ok := rib.routes[key]; !ok {
				continue
			}
			delete(rib.routes, key)
		} else {
			content := contentHash(r, attrs)
			if old, ok := rib.routes[key]; ok && old == content {
				continue
			}
			rib.routes[key] = content
		}
		changed = append(changed, r)
	}
	after := len(rib.routes)
	rib.mu.Unlock()

	p.metrics.routes.Add(float64(after - before))
	p.metrics.received.Add(float64(len(routes)))
	p.metrics.changed.Add(float64(len(changed)))
	if len(changed) > 0 {
		p.append(peer, attrs, changed)
	}
	if p.maxPrefixes > 0 && after > p.maxPrefixes {
		return fmt.Errorf("%w: %d", speaker.ErrMaxPrefixes, after)
	}
	return nil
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

// Mute ships what is pending and ignores everything after it.
func (p *Pipeline) Mute() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushLocked()
	p.muted = true
}

func (p *Pipeline) append(peer *pb.Peer, attrs *pb.Attributes, routes []*pb.Route) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.muted {
		return
	}
	if len(p.batch.GetRoutes())+len(routes) > maxBatchRoutes {
		p.flushLocked()
	}
	pi, ok := p.peers[peer.GetId()]
	if !ok {
		pi = uint32(len(p.batch.GetPeers())) //nolint:gosec // bounded by batch size
		p.batch.Peers = append(p.batch.Peers, peer)
		p.peers[peer.GetId()] = pi
	}
	var ai uint32
	if attrs != nil {
		if ai, ok = p.attrs[attrs.GetHash()]; !ok {
			ai = uint32(len(p.batch.GetAttributes())) //nolint:gosec // bounded by batch size
			p.batch.Attributes = append(p.batch.Attributes, attrs)
			p.attrs[attrs.GetHash()] = ai
		}
	}
	for _, r := range routes {
		r.Peer, r.Seq = pi, p.tick()
		if !r.GetWithdrawn() {
			r.Attributes = ai
		}
	}
	p.batch.Routes = append(p.batch.Routes, routes...)
}

func (p *Pipeline) control(c *pb.Control) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.muted {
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
	p.batch = &pb.Batch{BootId: p.bootID, Seq: p.nextSeq}
	p.peers = map[string]uint32{}
	p.attrs = map[uint64]uint32{}
}

func (p *Pipeline) flushLocked() {
	if len(p.batch.GetRoutes()) == 0 && len(p.batch.GetControls()) == 0 {
		return
	}
	if err := p.sink.Put(p.batch); err != nil {
		// Losing a batch silently would leave the database wrong for as long
		// as those routes stay stable, so this must be loud.
		p.metrics.lost.Add(float64(len(p.batch.GetRoutes())))
		p.log.Error("batch lost: could not write to spool", "error", err, "routes", len(p.batch.GetRoutes()),
			"bytes", proto.Size(p.batch))
	}
	p.reset()
}
