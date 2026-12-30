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
	// completeAfter is when a table counts as complete in any case. The server
	// cleans up after as long.
	completeAfter = 5 * time.Minute
	// DefaultSettle is for how long a table must be quiet before its End-of-RIB
	// counts. A router that has just started says it after seconds, when it has
	// sent what it knew by then, and goes on for minutes with what it learns.
	// Routes that are still to come would be withdrawn and stored again.
	DefaultSettle = time.Minute
	// A table is quiet while no more than one in so many of its routes is new.
	quietShare = 1000
	// maxMissed is how many checks may fail in a row. After more, something else
	// than the router was slow.
	maxMissed  = 4
	maxMissing = 100_000
	maxLost    = 100_000 // Sessions to remember while the server is away.
)

// Hold sets for how long the table of a session that ended is kept. Zero keeps
// none, and gives up those that are kept now.
func (p *Pipeline) Hold(d time.Duration) { p.hold.Store(int64(d)) }

// Understood is called when the server says that it knows about kept tables.
func (p *Pipeline) Understood() { p.forgetLost() }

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
	if !p.room(s, n) {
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

// room says whether that many routes more may be remembered for the router.
func (p *Pipeline) room(s *ribState, n int64) bool {
	limit := routerTables * int64(p.maxPrefixes)
	return limit <= 0 || s.total.kept.Load()+n <= limit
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
	if !p.room(before, int64(len(before.old)+len(before.routes))) {
		return false // Sessions that replace each other never settle it.
	}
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

// whole says whether every family of the session has ended, as far as the router
// says.
func (s *ribState) whole() bool {
	s.sizesMu.Lock()
	defer s.sizesMu.Unlock()
	fams := s.peer.GetFamilies()
	return len(fams) > 0 && !slices.ContainsFunc(fams, func(f string) bool { return !s.arrived[f] && !slices.Contains(s.ended, f) })
}

// settled says whether the table has stopped growing. The caller has its lock.
func (p *Pipeline) settled(s *ribState, now time.Time, late bool) bool {
	if late || s.missed > maxMissed || s.arrivals > len(s.routes)/quietShare {
		s.arrivals, s.quiet = 0, now
	}
	s.missed = 0
	return now.Sub(s.quiet) >= p.settleAfter || now.Sub(s.began) >= completeAfter
}

// conclude passes on that families are complete. The caller has the lock of the
// table.
func (p *Pipeline) conclude(s *ribState) {
	whole, ended := s.whole(), s.ended
	s.sizesMu.Lock()
	for _, f := range ended {
		s.arrived[f] = true
	}
	s.sizesMu.Unlock()
	s.ended = nil
	if whole {
		p.settle(s)
	}
	// The size first: a table that is complete must not look empty.
	p.control(&pb.Control{Seq: p.now(), Body: &pb.Control_TableSizes{TableSizes: &pb.TableSizes{Sizes: s.tables(s.peer.GetId())}}})
	for _, f := range ended {
		p.control(&pb.Control{Body: &pb.Control_EndOfRib{EndOfRib: &pb.EndOfRib{Peer: s.peer, Family: f}}})
	}
}

// expire settles tables that have become quiet, or whose router sends no
// End-of-RIB, and gives up those whose router did not return.
func (p *Pipeline) expire(now time.Time) {
	late := now.Sub(p.expired) > maxMissed*flushInterval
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
			s.missed++
			continue
		}
		if settled := p.settled(s, now, late); settled && !s.closed && len(s.ended) > 0 {
			p.conclude(s)
		}
		if !s.closed && !s.firstDrop.IsZero() && now.Sub(s.began) >= completeAfter {
			p.settle(s)
		}
		s.mu.Unlock()
	}
	p.expired = now
	p.handOver()
}

// GiveUp has the server withdraw every kept table in a way that older ones
// understand as well, and calls then when it is told. The caller has set the
// wait to zero. It does not wait itself, because the spool may be full.
func (p *Pipeline) GiveUp(then func()) { p.givenUp.Store(&then) }

// handOver finishes what GiveUp began, once no table is kept any longer.
func (p *Pipeline) handOver() {
	then := p.givenUp.Load()
	if then == nil || p.Kept() > 0 {
		return
	}
	p.givenUp.Store(nil)
	for _, peer := range p.forgetLost() {
		p.control(&pb.Control{Body: &pb.Control_PeerDown{PeerDown: &pb.PeerDown{Peer: peer, Reason: "the server does not keep its routes"}}})
	}
	(*then)()
}

// forgetLost returns the sessions whose table was lost since the last time.
func (p *Pipeline) forgetLost() []*pb.Peer {
	p.ribsMu.Lock()
	defer p.ribsMu.Unlock()
	lost := slices.Collect(maps.Values(p.lost))
	p.lost = map[string]*pb.Peer{}
	return lost
}

func (p *Pipeline) lose(s *ribState) {
	p.ribsMu.Lock()
	if len(p.lost) < maxLost {
		p.lost[s.peer.GetId()] = s.peer // An older server does not understand the next line.
	}
	p.ribsMu.Unlock()
	p.control(&pb.Control{Body: &pb.Control_TableLost{TableLost: &pb.TableLost{Peer: s.peer, Dropped: s.dropped.Load()}}})
}
