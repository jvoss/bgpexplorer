package collector

import (
	"maps"
	"slices"
	"time"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

// A session that ends says nothing about the routes of the router, and most of
// them are the same when it is back a moment later. So the collector keeps what
// it remembers of the table for a while. If the router returns in time, its new
// session goes on with that table, and only what differs is sent. The collector
// alone decides whether a table goes on or is lost. The server learns it from
// the stream, which is in order.

const (
	// completeAfter is when the table of a router that sends no End-of-RIB
	// counts as complete.
	completeAfter = 5 * time.Minute
	maxMissing    = 100_000
)

// Hold sets for how long the table of a session that ended is kept. Zero keeps
// none, and gives up those that are kept now.
func (p *Pipeline) Hold(d time.Duration) { p.hold.Store(int64(d)) }

// Renew names peers whose next session starts a new table, because the server
// does not trust the present one.
func (p *Pipeline) Renew(peers []string) {
	p.ribsMu.Lock()
	defer p.ribsMu.Unlock()
	p.renew = map[string]bool{}
	for _, id := range peers {
		p.renew[id] = true
	}
}

// Doubt is called when something that was sent is lost. No table that began
// before goes on after the end of its session.
func (p *Pipeline) Doubt() { p.doubts.Add(1) }

// Kept returns how many tables wait for their router.
func (p *Pipeline) Kept() int {
	p.ribsMu.RLock()
	defer p.ribsMu.RUnlock()
	return len(p.kept)
}

// waited says whether a table has waited for too long for its router.
func (p *Pipeline) waited(s *ribState, now time.Time) bool {
	return !s.firstDrop.IsZero() && now.Sub(s.firstDrop) >= time.Duration(p.hold.Load())
}

// fit says whether the server has all of a table.
func (p *Pipeline) fit(s *ribState) bool {
	return p.hold.Load() > 0 && s.doubts == p.doubts.Load()
}

// keep holds on to a table whose session has just ended. The caller has
// ribsMu. It returns false if the table is not worth it, or not allowed.
func (p *Pipeline) keep(s *ribState, now time.Time) bool {
	n := int64(s.routeCount()) //nolint:gosec // it fits into memory
	if n == 0 || !p.fit(s) || p.waited(s, now) {
		return false
	}
	if limit := routerTables * int64(p.maxPrefixes); limit > 0 && s.total.kept.Load()+n > limit {
		return false
	}
	if s.firstDrop.IsZero() {
		s.firstDrop = now
	}
	s.keptRoutes = n
	s.total.kept.Add(n)
	p.kept[s.peer.GetId()] = s
	return true
}

// unkeep takes a table back, or returns nil. The caller has ribsMu.
func (p *Pipeline) unkeep(id string) *ribState {
	s := p.kept[id]
	if s != nil {
		delete(p.kept, id)
		s.total.kept.Add(-s.keptRoutes)
	}
	return s
}

// resume makes a new session go on with the table of the one before, if that is
// safe. The caller has the lock of the new one, and the old one is closed.
func (p *Pipeline) resume(s, before *ribState, renew bool, now time.Time) bool {
	if renew || !p.fit(before) || p.waited(before, now) || !sameTable(before.peer, s.peer) {
		return false
	}
	before.mu.Lock()
	defer before.mu.Unlock()
	s.table, s.doubts, s.firstDrop = before.table, before.doubts, before.firstDrop
	if s.firstDrop.IsZero() { // Nobody noticed the end.
		s.firstDrop = now
	}
	s.old, before.old = union(before.old, before.routes), nil
	before.sizesMu.Lock()
	defer before.sizesMu.Unlock()
	s.sizesMu.Lock()
	defer s.sizesMu.Unlock()
	s.oldSizes = maps.Clone(before.sizes)
	for family, n := range before.oldSizes {
		s.oldSizes[family] += n
	}
	before.routes = nil
	return true
}

// union puts two parts of a table together. No route is in both.
func union(a, b map[uint64]uint64) map[uint64]uint64 {
	if len(a) < len(b) {
		a, b = b, a
	}
	maps.Copy(a, b)
	return a
}

// sameTable says whether rows of two sessions look the same apart from the
// routes. Routes that are not sent again keep what was stored with them.
func sameTable(a, b *pb.Peer) bool {
	return a.GetRouterName() == b.GetRouterName() && a.GetAsn() == b.GetAsn() && a.GetBgpId() == b.GetBgpId() &&
		slices.Equal(slices.Sorted(slices.Values(a.GetFamilies())), slices.Sorted(slices.Values(b.GetFamilies())))
}

// settle tells the server which routes of the kept table did not return, once
// the new one is complete. The caller has the lock of the table, so that none
// of them can return in between.
func (p *Pipeline) settle(s *ribState) {
	keys := make([]uint64, 0, len(s.old))
	for key := range s.old {
		keys = append(keys, key)
	}
	s.sizesMu.Lock()
	s.oldSizes = nil
	s.sizesMu.Unlock()
	s.old, s.firstDrop = nil, time.Time{}
	for part := range slices.Chunk(keys, maxMissing) {
		p.control(&pb.Control{Body: &pb.Control_Missing{Missing: &pb.Missing{Peer: s.peer, Keys: part}}})
	}
}

// expire settles tables of routers that send no End-of-RIB, and gives up those
// whose router did not return.
func (p *Pipeline) expire(now time.Time) {
	var lost []*ribState
	p.ribsMu.Lock()
	ribs := slices.Collect(maps.Values(p.ribs))
	for id, s := range p.kept {
		if s.dropped.Load() > 0 && p.waited(s, now) { // Not before the server knows of the end.
			lost = append(lost, p.unkeep(id))
		}
	}
	p.ribsMu.Unlock()
	for _, s := range lost {
		p.lose(s)
	}
	for _, s := range ribs {
		if !s.mu.TryLock() {
			continue
		}
		if !s.closed && !s.firstDrop.IsZero() && now.Sub(s.began) >= completeAfter {
			p.settle(s)
		}
		s.mu.Unlock()
	}
}

func (p *Pipeline) lose(s *ribState) {
	p.control(&pb.Control{Body: &pb.Control_TableLost{TableLost: &pb.TableLost{Peer: s.peer, Dropped: s.dropped.Load()}}})
}
