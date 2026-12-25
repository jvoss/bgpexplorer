// Package damp slows down routers whose sessions keep resetting. Every reset
// makes a router send its whole table again, so an unstable one would
// otherwise cost as much as hundreds of healthy ones.
package damp

import (
	"net/netip"
	"sync"
	"time"
)

const (
	free   = 3                // Short sessions before the first penalty.
	base   = 30 * time.Second // First penalty, which then doubles.
	most   = 5 * time.Minute
	stable = 10 * time.Minute // A session this long clears the record.
)

type record struct {
	short   int
	until   time.Time
	counted time.Time
	last    time.Time
}

// Gate remembers how the sessions of each address ended.
type Gate struct {
	mu   sync.Mutex
	now  func() time.Time
	seen map[netip.Addr]*record
}

// New returns a gate that lets everyone in. A nil clock means the real one.
func New(clock func() time.Time) *Gate {
	if clock == nil {
		clock = time.Now
	}
	return &Gate{now: clock, seen: map[netip.Addr]*record{}}
}

// Wait returns how long an address has to stay away. Zero lets it in.
func (g *Gate) Wait(a netip.Addr) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r := g.seen[a]; r != nil {
		return max(0, r.until.Sub(g.now()))
	}
	return 0
}

// Ended records a session that was up, and returns the penalty. A session that
// was closed for a cause that will be there next time gets the longest one.
func (g *Gate) Ended(a netip.Addr, lasted time.Duration, hopeless bool) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for k, r := range g.seen { // Bounds the map when a whole range may connect.
		if now.Sub(r.last) > 2*stable {
			delete(g.seen, k)
		}
	}
	if lasted >= stable && !hopeless {
		delete(g.seen, a)
		return 0
	}
	r := g.seen[a]
	if r == nil {
		r = &record{}
		g.seen[a] = r
	}
	r.last = now
	if !hopeless && now.Add(-lasted).Before(r.counted) {
		return 0 // It was up during the last reset, so it ended with it.
	}
	r.counted = now
	r.short++
	wait := time.Duration(0)
	if n := r.short - free; n > 0 {
		wait = min(most, base<<min(n-1, 10))
	}
	if hopeless {
		wait = most
	}
	r.until = now.Add(wait)
	return wait
}

// Reset forgets every penalty, for when an operator changed something.
func (g *Gate) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.seen)
}
