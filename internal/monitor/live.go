package monitor

import (
	"context"
	"fmt"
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
}

func (w *watch) hear(u sources.PublicUpdate) {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := route{u.Prefix, u.Collector + " " + u.Peer}
	last, had := w.routes[k]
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

func (w *watch) forget(before time.Time, prefixes []netip.Prefix) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, u := range w.routes {
		if u.Time.Before(before) || !slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return inside(k.prefix, p) }) {
			delete(w.routes, k)
		}
	}
}

func inside(p, of netip.Prefix) bool { return of.Bits() <= p.Bits() && of.Contains(p.Addr()) }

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
	var following []netip.Prefix
	wait := time.NewTicker(lookEvery)
	defer wait.Stop()
	for {
		feed, want, err := r.wanted(ctx)
		if err != nil && ctx.Err() == nil {
			r.log.Warn("could not read what to follow", "error", err)
		}
		if err == nil && !slices.Equal(want, following) {
			stop()
			wg.Wait()
			following = want
			r.live.forget(time.Now().Add(-staleAfter), want)
			stop = func() {}
			if len(want) > 0 {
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

// wanted lists the prefixes of public monitors that may be looked up.
func (r *Runner) wanted(ctx context.Context) (sources.Feed, []netip.Prefix, error) {
	ms, err := r.meta.Monitors(ctx)
	if err != nil {
		return nil, nil, err
	}
	var all []netip.Prefix
	for i := range ms {
		if ms[i].Enabled && ms[i].Kind == Public {
			all = append(all, ms[i].Config.Prefixes...)
		}
	}
	feed, allowed, err := r.out.Feed(ctx, all)
	slices.SortFunc(allowed, netip.Prefix.Compare)
	allowed = slices.Compact(allowed)
	return feed, allowed[:min(len(allowed), maxFollowed)], err
}

func (r *Runner) keep(ctx context.Context, feed sources.Feed, prefixes []netip.Prefix) {
	wait := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		r.log.Info("following public route changes", "source", feed.Info().Name, "prefixes", len(prefixes))
		err := feed.Follow(ctx, prefixes, r.live.hear)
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
		x.heard()
		found = append(found, x.found...)
	}
	_, err = r.meta.RecordAnomalies(ctx, found)
	return err
}

// heard judges what the live feed said last. It is part of the regular check
// too, so that a finding stays open while vantage points still have the route.
func (r *run) heard() {
	c := &r.m.Config
	type offence struct {
		what   string
		prefix netip.Prefix
		asn    uint32
	}
	seen := map[offence][]sources.PublicUpdate{}
	r.live.mu.Lock()
	peers := r.live.peers
	for k, u := range r.live.routes {
		i := slices.IndexFunc(c.Prefixes, func(p netip.Prefix) bool { return inside(k.prefix, p) })
		if i < 0 || r.now.Sub(u.Time) > staleAfter {
			continue
		}
		if u.Withdrawn {
			if k.prefix == c.Prefixes[i] {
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
