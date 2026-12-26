package monitor

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/sources"
)

const (
	batchEvery  = 2 * time.Second
	lookEvery   = 15 * time.Second // How soon a new monitor is followed.
	staleAfter  = 24 * time.Hour
	maxFollowed = 200
	maxTracked  = 200000
	maxQueue    = 20000
	// perMinute bounds what a noisy range costs to store: at most some 100 MB a
	// day. Checks still see everything.
	perMinute = 5000
	// usualPeers stands in until a lookup says how many vantage points there are.
	usualPeers = 300
)

// route is what one vantage point last said about one prefix.
type route struct {
	prefix netip.Prefix
	peer   string
}

// watch is what the live feed adds to the regular checks.
type watch struct {
	mu     sync.Mutex
	routes map[route]sources.PublicUpdate
	queue  []sources.PublicUpdate
	minute int64
	kept   int // In this minute.
	peers  int // Vantage points in total, from the last lookup.
	scope  scope
}

// scope tells quickly what belongs to what is followed.
type scope struct {
	prefixes map[netip.Prefix]bool
	lengths  []int // That occur among them.
	networks []uint32
}

func newScope(f sources.Followed) scope {
	s := scope{prefixes: map[netip.Prefix]bool{}, networks: f.Networks}
	for _, p := range f.Prefixes {
		p = p.Masked()
		s.prefixes[p] = true
		if !slices.Contains(s.lengths, p.Bits()) {
			s.lengths = append(s.lengths, p.Bits())
		}
	}
	return s
}

// covers reports whether a prefix is one of them or inside one.
func (s *scope) covers(p netip.Prefix) bool {
	return slices.ContainsFunc(s.lengths, func(bits int) bool {
		if bits > p.Bits() {
			return false
		}
		around, err := p.Addr().Prefix(bits)
		return err == nil && s.prefixes[around]
	})
}

func (s *scope) holds(u *sources.PublicUpdate) bool {
	return s.covers(u.Prefix) || (!u.Withdrawn && len(u.Path) > 0 && slices.Contains(s.networks, u.Path[len(u.Path)-1]))
}

func (w *watch) hear(u sources.PublicUpdate) {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := route{u.Prefix, u.Collector + " " + u.Peer}
	last, had := w.routes[k]
	if !had && !w.scope.holds(&u) {
		return // It came along with something else.
	}
	if had || len(w.routes) < maxTracked {
		w.routes[k] = u
	}
	// Vantage points repeat themselves a lot, for changes that do not matter here.
	if had && last.Withdrawn == u.Withdrawn && slices.Equal(last.Path, u.Path) {
		return
	}
	if minute := u.Time.Unix() / 60; minute != w.minute {
		w.minute, w.kept = minute, 0
	}
	if w.kept++; w.kept <= perMinute && len(w.queue) < maxQueue {
		w.queue = append(w.queue, u)
	}
}

func (w *watch) take() []sources.PublicUpdate {
	w.mu.Lock()
	defer w.mu.Unlock()
	q := w.queue
	w.queue = nil
	return q
}

// follow turns to something else, and drops what is old or not part of it.
func (w *watch) follow(f sources.Followed, before time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.scope = newScope(f)
	for k, u := range w.routes {
		if u.Time.Before(before) || !w.scope.holds(&u) {
			delete(w.routes, k)
		}
	}
}

// Follow listens to the live feed for as long as it is on and there is
// something to follow.
func (r *Runner) Follow(ctx context.Context) {
	if r.out == nil {
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	stop := func() {}
	defer func() { stop() }()
	var following sources.Followed
	wait := time.NewTicker(lookEvery)
	defer wait.Stop()
	for {
		feed, want, err := r.wanted(ctx)
		if err != nil && ctx.Err() == nil {
			r.log.Warn("could not read what to follow", "error", err)
		}
		if err == nil && (!slices.Equal(want.Prefixes, following.Prefixes) || !slices.Equal(want.Networks, following.Networks)) {
			stop()
			wg.Wait()
			following = want
			r.live.follow(want, time.Now().Add(-staleAfter))
			stop = func() {}
			if len(want.Prefixes)+len(want.Networks) > 0 {
				fctx, cancel := context.WithCancel(ctx)
				stop = cancel
				wg.Go(func() { r.keep(fctx, feed, want) })
				wg.Go(func() { r.digest(fctx) })
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
	}
}

// wanted lists what public monitors follow and may be looked up.
func (r *Runner) wanted(ctx context.Context) (sources.Feed, sources.Followed, error) {
	ms, err := r.meta.Monitors(ctx)
	if err != nil {
		return nil, sources.Followed{}, err
	}
	var all sources.Followed
	for i := range ms {
		if ms[i].Enabled && ms[i].Kind == Public {
			x := &run{Runner: r, m: &ms[i], ctx: ctx}
			if err := x.recall(); err != nil {
				return nil, sources.Followed{}, err
			}
			all.Prefixes = append(all.Prefixes, x.prefixes()...)
			all.Networks = append(all.Networks, ms[i].Config.Networks...)
		}
	}
	feed, may, err := r.out.Feed(ctx, all)
	may.Prefixes = sources.Outermost(may.Prefixes)
	may.Prefixes = may.Prefixes[:min(len(may.Prefixes), maxFollowed)]
	slices.Sort(may.Networks)
	may.Networks = slices.Compact(may.Networks)
	return feed, may, err
}

func (r *Runner) keep(ctx context.Context, feed sources.Feed, what sources.Followed) {
	wait := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		r.log.Info("following public route changes", "source", feed.Info().Name, "prefixes", len(what.Prefixes), "networks", len(what.Networks))
		err := feed.Follow(ctx, what, r.live.hear)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			wait = time.Second
		}
		r.log.Warn("lost the live feed", "source", feed.Info().Name, "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Minute)
	}
}

// digest stores what was heard and checks it right away.
func (r *Runner) digest(ctx context.Context) {
	t := time.NewTicker(batchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		q := r.live.take()
		if len(q) == 0 {
			continue
		}
		if err := r.Heard(ctx, q); err != nil && ctx.Err() == nil {
			r.log.Warn("could not process public route changes", "error", err)
		}
	}
}

// Heard stores updates and raises what monitors have against them.
func (r *Runner) Heard(ctx context.Context, us []sources.PublicUpdate) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := r.routes.SaveOutside(ctx, us); err != nil {
		r.log.Warn("could not store public route changes", "error", err)
	}
	if err := r.meta.Notify(ctx, `{"topic":"public"}`); err != nil {
		r.log.Warn("could not announce public route changes", "error", err)
	}
	ms, err := r.meta.Monitors(ctx)
	if err != nil {
		return err
	}
	var found []metastore.Anomaly
	for i := range ms {
		m := &ms[i]
		if !m.Enabled || m.Kind != Public {
			continue
		}
		x := &run{Runner: r, m: m, now: time.Now(), ctx: ctx}
		if err := x.recall(); err != nil {
			return err
		}
		if err := x.heard(); err != nil {
			return err
		}
		found = append(found, x.found...)
	}
	_, err = r.meta.RecordAnomalies(ctx, found)
	return err
}

// heard judges what the live feed said last. It is part of the regular check
// too, so that a finding stays open while vantage points still have the route.
func (r *run) heard() error {
	c := &r.m.Config
	mine := newScope(sources.Followed{Prefixes: r.prefixes(), Networks: c.Networks})
	fresh := map[uint32]map[netip.Prefix]int{} // Vantage points that see what nobody knew.
	type offence struct {
		what   string
		prefix netip.Prefix
		asn    uint32
	}
	seen := map[offence][]sources.PublicUpdate{}
	r.live.mu.Lock()
	peers := r.live.peers
	for k, u := range r.live.routes {
		if r.now.Sub(u.Time) > staleAfter || !mine.holds(&u) {
			continue
		}
		if !u.Withdrawn && len(u.Path) > 0 {
			origin := u.Path[len(u.Path)-1]
			if known, ok := r.known[origin]; ok {
				if _, ok := known[k.prefix]; !ok && r.wants(k.prefix) {
					if fresh[origin] == nil {
						fresh[origin] = map[netip.Prefix]int{}
					}
					fresh[origin][k.prefix]++
				}
			}
		}
		if !mine.covers(k.prefix) {
			continue
		}
		if u.Withdrawn {
			if mine.prefixes[k.prefix] {
				o := offence{"visibility", k.prefix, 0}
				seen[o] = append(seen[o], u)
			}
			continue
		}
		what, asn := judge(c, u.Path)
		if what != "" {
			o := offence{what, k.prefix, asn}
			seen[o] = append(seen[o], u)
		}
	}
	r.live.mu.Unlock()
	if peers == 0 {
		peers = usualPeers
	}
	for o, us := range seen {
		slices.SortFunc(us, func(a, b sources.PublicUpdate) int { return a.Time.Compare(b.Time) })
		first := us[0]
		details := map[string]any{"source": "ris-live", "vantage_points": len(us), "since": first.Time, "as_path": join(first.Path), "seen_from": first.Collector}
		points := fmt.Sprintf("%d vantage points", len(us))
		if len(us) == 1 {
			points = "1 vantage point"
		}
		if o.what == "visibility" {
			if limit := float64(peers) * (100 - c.MinVisibility) / 100; c.MinVisibility > 0 && float64(len(us)) > limit {
				r.add(fmt.Sprintf("%s lost %s", points, o.prefix), "", "", o.prefix.String(), details, "live", o.what, o.prefix.String())
			}
			continue
		}
		if len(us) < c.MinVantagePoints {
			continue
		}
		details[o.what] = o.asn
		title := fmt.Sprintf("AS%d announces %s, seen by %s", o.asn, o.prefix, points)
		if o.what == "upstream" {
			title = fmt.Sprintf("%s leaves through AS%d, seen by %s", o.prefix, o.asn, points)
		}
		r.add(title, "", "", o.prefix.String(), details, "live", o.what, o.prefix.String(), strconv.FormatUint(uint64(o.asn), 10))
	}
	for asn, ps := range fresh {
		maps.DeleteFunc(ps, func(_ netip.Prefix, n int) bool { return n < c.MinVantagePoints })
		if err := r.learn(asn, slices.Collect(maps.Keys(ps)), r.now); err != nil {
			return err
		}
	}
	r.appeared()
	return nil
}

// judge says what is wrong with a public path, and which AS is behind it.
func judge(c *metastore.MonitorConfig, path []uint32) (what string, asn uint32) {
	if len(path) == 0 {
		return "", 0
	}
	path = slices.Compact(slices.Clone(path))
	origin := path[len(path)-1]
	if len(c.Origins) > 0 && !slices.Contains(c.Origins, origin) {
		return "origin", origin
	}
	if len(c.Upstreams) > 0 {
		// Our own ASes can follow each other. The first other one is the upstream.
		for i := len(path) - 1; i >= 0; i-- {
			if path[i] != origin && !slices.Contains(c.Origins, path[i]) {
				if slices.Contains(c.Upstreams, path[i]) {
					return "", 0
				}
				return "upstream", path[i]
			}
		}
	}
	return "", 0
}

func join(path []uint32) string {
	var b []byte
	for i, n := range path {
		if i > 0 {
			b = append(b, ' ')
		}
		b = strconv.AppendUint(b, uint64(n), 10)
	}
	return string(b)
}
