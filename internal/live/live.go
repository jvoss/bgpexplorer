// Package live tells open pages what changed. Ingest publishes route changes,
// database triggers publish the rest, and PostgreSQL carries both to every API
// server, so that any number of either can run.
package live

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Topics.
const (
	Routes = "routes"
	// Network is the collectors and their sessions.
	Network   = "network"
	Anomalies = "anomalies"
	// Resync means that notifications may have been lost.
	Resync = "resync"
	Health = "health"
	// Collectors is what collectors are told to accept.
	Collectors = "collectors"
	// Theme is how the site looks.
	Theme = "theme"
)

type message struct {
	Topic string `json:"topic"`
	// Count, Keys and More describe route changes. More means that Keys is
	// not complete. Open counts those that everybody may know of who sees the
	// global table.
	Count int      `json:"n,omitempty"`
	Open  int      `json:"o,omitempty"`
	Keys  []string `json:"k,omitempty"`
	More  bool     `json:"more,omitempty"`
}

const (
	maxPayload  = 7500 // PostgreSQL allows 8000 bytes.
	maxPayloads = 8    // For each flush. A table transfer changes far more than anyone watches.
	flushEvery  = 500 * time.Millisecond
)

// Bus is the part of the metadata store this package needs.
type Bus interface {
	Notify(ctx context.Context, payload string) error
	Listen(ctx context.Context, ready func(), receive func(payload string)) error
}

// Publisher collects route changes and announces them twice a second.
type Publisher struct {
	bus   Bus
	log   *slog.Logger
	mu    sync.Mutex
	count int
	open  int
	size  int
	more  bool
	keys  map[string]struct{}
}

// NewPublisher returns a publisher. It sends nothing until Run is called.
func NewPublisher(bus Bus, log *slog.Logger) *Publisher {
	return &Publisher{bus: bus, log: log, keys: map[string]struct{}{}}
}

// Changed notes that n routes changed, among them those with the given keys,
// which are prefixes or NLRI. open of them are public addresses in the global
// table, or in a VRF that is open to guests.
func (p *Publisher) Changed(n, open int, keys func(yield func(string) bool)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.count += n
	p.open += open
	for k := range keys {
		if p.more {
			return
		}
		if _, ok := p.keys[k]; ok || k == "" {
			continue
		}
		if p.size += len(k) + 3; p.size > maxPayload*maxPayloads {
			p.more = true
			return
		}
		p.keys[k] = struct{}{}
	}
}

// Run sends notifications until the context ends.
func (p *Publisher) Run(ctx context.Context) {
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, m := range p.take() {
				b, err := json.Marshal(m)
				if err == nil {
					err = p.bus.Notify(ctx, string(b))
				}
				if err != nil && ctx.Err() == nil {
					p.log.Warn("could not announce route changes", "error", err)
				}
			}
		}
	}
}

func (p *Publisher) take() []message {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.count == 0 {
		return nil
	}
	msgs, size := []message{{Topic: Routes, Count: p.count, Open: p.open, More: p.more}}, 0
	if !p.more { // An incomplete list helps nobody.
		for k := range p.keys {
			if size += len(k) + 3; size > maxPayload {
				msgs, size = append(msgs, message{Topic: Routes}), len(k)+3
			}
			m := &msgs[len(msgs)-1]
			m.Keys = append(m.Keys, k)
		}
	}
	p.count, p.open, p.size, p.more, p.keys = 0, 0, 0, false, map[string]struct{}{}
	return msgs
}

// Update is what a page learns.
type Update struct {
	Topics  []string `json:"topics" doc:"What changed: routes, network, anomalies, vrfs, alerts, collectors, theme, sign-in, health, or resync when changes may have been missed"`
	Routes  int      `json:"routes" doc:"Route changes since the last message. For guests and limited accounts only those in the tables that are open, if their rule shows the whole global table"`
	Watched bool     `json:"watched" doc:"Whether the watched destination may be among them"`
}

// Hub passes notifications to the pages one server serves.
type Hub struct {
	bus  Bus
	log  *slog.Logger
	mu   sync.Mutex
	subs map[*Subscriber]struct{}
	then func(topic string)
}

// NewHub returns a hub. It receives nothing until Run is called.
func NewHub(bus Bus, log *slog.Logger) *Hub {
	return &Hub{bus: bus, log: log, subs: map[*Subscriber]struct{}{}}
}

// Run follows the bus until the context ends, reconnecting as needed.
func (h *Hub) Run(ctx context.Context) {
	for ctx.Err() == nil {
		err := h.bus.Listen(ctx, func() { h.send(&message{Topic: Resync}) }, h.receive)
		if ctx.Err() != nil {
			return
		}
		h.log.Warn("lost the change feed, reconnecting", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func (h *Hub) receive(payload string) {
	m := message{}
	if json.Unmarshal([]byte(payload), &m) == nil {
		h.send(&m)
	}
}

// Announce tells the pages of this server that a topic changed.
func (h *Hub) Announce(topic string) { h.send(&message{Topic: topic}) }

// First calls f with every topic that changed, before any page learns of it.
// f must not wait for anything.
func (h *Hub) First(f func(topic string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.then = f
}

func (h *Hub) send(m *message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.then != nil {
		h.then(m.Topic)
	}
	for s := range h.subs {
		s.add(m)
	}
}

// Subscriber gathers changes until its page is ready for them, so a slow page
// costs no memory and gets fewer, larger messages.
type Subscriber struct {
	watch  watch
	mu     sync.Mutex
	topics map[string]struct{}
	next   Update
	ready  chan struct{}
	// See Limit.
	limited, vague, counts bool
}

// Limit is for people who may see only some routes. They learn about changes of
// what they watch if open says that they may see it. Keys do not say which
// customer a route belongs to, so for anything else they learn only that
// something changed somewhere, and the reader of Ready must not pass that on
// often. With counts they also learn how many open routes changed.
func (s *Subscriber) Limit(open, counts bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limited, s.vague, s.counts = true, !open, counts
}

// Subscribe registers a page. target is an address, a prefix, an NLRI, or
// empty. Call the returned function when the page goes away.
func (h *Hub) Subscribe(target string) (*Subscriber, func()) {
	s := &Subscriber{watch: parseWatch(target), topics: map[string]struct{}{}, ready: make(chan struct{}, 1)}
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	return s, func() {
		h.mu.Lock()
		delete(h.subs, s)
		h.mu.Unlock()
	}
}

func (s *Subscriber) add(m *message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limited {
		if m.Topic != Routes && m.Topic != Resync && m.Topic != Health && m.Topic != Theme {
			return
		}
		changed := m.Topic == Routes && (s.vague || m.More || s.watch.any(m.Keys))
		n := 0
		if s.counts {
			n = m.Open
		}
		if m.Topic == Routes && !changed {
			if n > 0 {
				s.next.Routes += n
				s.wake()
			}
			return
		}
		m = &message{Topic: m.Topic, Count: n, More: changed}
	}
	if _, ok := s.topics[m.Topic]; !ok {
		s.topics[m.Topic] = struct{}{}
		s.next.Topics = append(s.next.Topics, m.Topic)
	}
	s.next.Routes += m.Count
	s.next.Watched = s.next.Watched || m.More || s.watch.any(m.Keys)
	s.wake()
}

func (s *Subscriber) wake() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// Ready receives a value when Take has something to return.
func (s *Subscriber) Ready() <-chan struct{} { return s.ready }

// Take returns everything since the last call.
func (s *Subscriber) Take() Update {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.next
	if c.Topics == nil { // Only a count.
		c.Topics = []string{}
	}
	s.next = Update{}
	clear(s.topics)
	return c
}

// watch decides whether a changed key matters to a page.
type watch struct {
	text   string
	prefix netip.Prefix
}

func parseWatch(s string) watch {
	w := watch{text: strings.TrimSpace(s)}
	if p, err := netip.ParsePrefix(w.text); err == nil {
		w.prefix = p.Masked()
	} else if a, err := netip.ParseAddr(w.text); err == nil {
		w.prefix = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
	}
	return w
}

func (w *watch) any(keys []string) bool {
	if w.text == "" {
		return false
	}
	for _, k := range keys {
		if k == w.text {
			return true
		}
		if !w.prefix.IsValid() {
			continue
		}
		// Routers use the longest match, so any covering route can matter.
		if p, err := netip.ParsePrefix(k); err == nil && p.Bits() <= w.prefix.Bits() && p.Contains(w.prefix.Addr()) {
			return true
		}
	}
	return false
}
