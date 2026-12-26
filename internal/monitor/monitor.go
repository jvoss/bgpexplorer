// Package monitor checks the conditions that people define. What it finds
// becomes anomalies, so alerts, history and acknowledgement work as for the
// built-in detectors.
package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
	"github.com/jvoss/bgpexplorer/internal/sources"
)

// Kind is the anomaly kind of everything that monitors find.
const Kind = "monitor"

// Monitor kinds.
const (
	Threshold = "threshold"
	Change    = "change"
	Expect    = "expect"
	Public    = "public"
)

// Presence stands among the attributes for routes that come and go.
const Presence = "presence"

const (
	parallel    = 4
	timeout     = 45 * time.Second
	settle      = 5 * time.Second // As for the detectors.
	publicEvery = 5 * time.Minute
	changeQuiet = time.Hour // How long a change stays open.
	maxFindings = 50        // Per monitor and run. More than that is one event.
	maxShifts   = 20000
	maxBacklog  = 15 * time.Minute // Of changes, after failures.
)

// Error explains to its author what is wrong with a monitor.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func bad(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Check validates a monitor.
func Check(m *metastore.Monitor, names search.Lookup) error {
	c := &m.Config
	if _, err := search.Parse(c.Query, names); err != nil {
		return err
	}
	if c.Query == "" && (m.Kind == Change || m.Kind == Expect) {
		return bad("Say which routes to watch, for example 203.0.113.0/24 or origin:65000.")
	}
	switch m.Kind {
	case Threshold:
		if c.Metric == "" || c.Per == "" {
			return bad("Choose what to measure, and for whom.")
		}
		if c.Below == nil && c.Above == nil && c.DropsPercent == 0 && c.RisesPercent == 0 {
			return bad("Set at least one limit.")
		}
		if c.Below != nil && c.Above != nil && *c.Below > *c.Above {
			return bad("With these limits every value would be wrong. The lower one must be below the upper one.")
		}
		if (c.DropsPercent > 0 || c.RisesPercent > 0) && c.Window < 2 {
			return bad("A drop or rise needs a window of at least 2 minutes.")
		}
	case Change:
		if len(c.Attributes) == 0 {
			return bad("Choose at least one attribute.")
		}
		for _, a := range c.Attributes {
			if _, ok := routestore.Watched[a]; !ok && a != Presence {
				return bad("%q is not an attribute that can be watched.", a)
			}
		}
	case Expect:
		if strings.TrimSpace(c.Must) == "" {
			return bad("Say what the routes have to match, for example origin:65000.")
		}
		if _, err := search.Parse(c.Must, names); err != nil {
			return err
		}
	case Public:
		if len(c.Prefixes) == 0 && len(c.Networks) == 0 {
			return bad("Add at least one prefix, or the AS number of a network to follow.")
		}
		if slices.Contains(c.Networks, 0) {
			return bad("AS0 is not a network.")
		}
		if len(c.Networks) == 0 && len(c.Origins) == 0 && len(c.Upstreams) == 0 && c.MinVisibility == 0 {
			return bad("Name the AS numbers that may announce the prefixes, or a visibility they need.")
		}
	default:
		return bad("The kind must be threshold, change, expect or public.")
	}
	return nil
}

// Runner checks the monitors.
type Runner struct {
	routes *routestore.Store
	meta   *metastore.Store
	out    *sources.Set
	log    *slog.Logger
	last   map[int64]*memory
	live   watch
}

// memory is what a monitor remembers between two runs. A new leader starts
// without it, which at most delays something by a minute.
type memory struct {
	version time.Time
	at      time.Time            // End of the last run.
	since   map[string]time.Time // Since when a limit is broken.
	looked  map[netip.Prefix]looked
}

// New returns a runner. Without sources, public monitors report that.
func New(r *routestore.Store, m *metastore.Store, out *sources.Set, log *slog.Logger) *Runner {
	return &Runner{routes: r, meta: m, out: out, log: log, last: map[int64]*memory{}, live: watch{routes: map[route]sources.PublicUpdate{}}}
}

// Run checks every monitor once. One that fails does not stop the others.
func (r *Runner) Run(ctx context.Context, now time.Time) error {
	ms, err := r.meta.Monitors(ctx)
	if err != nil {
		return err
	}
	keep := map[int64]*memory{}
	var g errgroup.Group
	g.SetLimit(parallel)
	for i := range ms {
		m := &ms[i]
		if !m.Enabled {
			continue
		}
		mem := r.last[m.ID]
		if mem == nil || !mem.version.Equal(m.UpdatedAt) {
			mem = &memory{version: m.UpdatedAt, since: map[string]time.Time{}}
		}
		keep[m.ID] = mem
		if m.Kind == Public && now.Sub(mem.at) < publicEvery {
			continue
		}
		g.Go(func() error {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return r.one(ctx, m, mem, now)
		})
	}
	err = g.Wait()
	r.last = keep
	return err //nolint:wrapcheck // every part wraps its own
}

func (r *Runner) one(ctx context.Context, m *metastore.Monitor, mem *memory, now time.Time) error {
	run := &run{Runner: r, m: m, mem: mem, now: now, ctx: ctx, names: search.Catalog(ctx, r.meta)}
	check := map[string]func() error{Threshold: run.threshold, Change: run.change, Expect: run.expect, Public: run.public}[m.Kind]
	problem, quiet := "", time.Duration(0)
	if m.Kind == Change {
		quiet = changeQuiet
	}
	if err := check(); err != nil {
		problem = explain(err)
		r.log.Warn("monitor failed", "monitor", m.Name, "error", err)
	} else {
		if _, err := r.meta.RecordAnomalies(ctx, run.found); err != nil {
			return err
		}
		mem.at = now
	}
	holding := make([]string, len(run.found))
	for i := range run.found {
		holding[i] = run.found[i].Fingerprint
	}
	// Whatever happened to the check, its outcome has to be stored.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return r.meta.MonitorRan(ctx, m, problem, holding, quiet)
}

func explain(err error) string {
	var s *search.Error
	var e *Error
	switch {
	case errors.As(err, &s):
		return s.Error()
	case errors.As(err, &e):
		return e.Error()
	case errors.Is(err, routestore.ErrQueryTooExpensive), errors.Is(err, context.DeadlineExceeded):
		return "Checking takes too long. Narrow it down with a prefix, a router or a family."
	default:
		return "Could not check. The next try is in a minute."
	}
}

// run is one check of one monitor.
type run struct {
	*Runner
	ctx   context.Context //nolint:containedctx // lives as long as the check
	m     *metastore.Monitor
	mem   *memory
	now   time.Time
	names search.Lookup
	found []metastore.Anomaly
	known map[uint32]metastore.NetworkPrefixes // Of the networks that the monitor follows.
}

func (r *run) add(title, family, rd, nlri string, details map[string]any, id ...string) {
	details["monitor"], details["monitor_id"] = r.m.Name, r.m.ID
	b, err := json.Marshal(details)
	if err != nil {
		b = []byte("{}")
	}
	r.found = append(r.found, metastore.Anomaly{Fingerprint: metastore.MonitorFingerprint(r.m.ID) + strings.Join(id, "|"), Kind: Kind, Severity: r.m.Severity,
		Title: r.m.Name + ": " + title, Family: family, NLRI: nlri, RD: rd, Details: b, LastSeen: r.now})
}

// filter reads the query, and leaves out what redundant collectors repeat.
func (r *run) filter(at time.Time) (*routestore.Filter, []routestore.View, error) {
	f, err := search.Parse(r.m.Config.Query, r.names)
	if err != nil {
		return nil, nil, err
	}
	cs, err := r.meta.Standbys(r.ctx, at)
	vs := make([]routestore.View, len(cs))
	for i, c := range cs {
		vs[i] = routestore.View(c)
	}
	return f, vs, err
}

var units = map[routestore.Metric]string{
	routestore.MetricRoutes: "routes", routestore.MetricDestinations: "destinations", routestore.MetricRouters: "routers with a route",
	routestore.MetricOrigins: "origin ASes", routestore.MetricPaths: "different AS paths", routestore.MetricNextHops: "next hops",
	routestore.MetricPathLength: "ASes on the average path", routestore.MetricUpdates: "updates a minute",
}

func number(v float64) string { return strconv.FormatFloat(float64(int64(v*10+0.5))/10, 'f', -1, 64) }

func (r *run) threshold() error {
	c := &r.m.Config
	f, standby, err := r.filter(time.Time{})
	if err != nil {
		return err
	}
	f.Skip = standby
	metric := routestore.Metric(c.Metric)
	values, err := r.routes.Measure(r.ctx, f, metric, c.Per, r.now)
	if err != nil {
		return err
	}
	window := time.Duration(c.Window) * time.Minute
	past, err := r.routes.PastMeasured(r.ctx, r.m.ID, r.now, max(window, 2*time.Minute))
	if err != nil {
		return err
	}
	before := map[string]*routestore.Past{}
	have := map[string]bool{}
	for _, v := range values {
		have[v.Subject] = true
	}
	for i := range past {
		p := &past[i]
		before[p.Subject] = p
		// A router that lost everything has no row. It counts as zero for a day.
		if !have[p.Subject] && r.now.Sub(p.Seen) < 24*time.Hour {
			values = append(values, routestore.Measured{Subject: p.Subject})
		}
	}
	if err := r.routes.SaveMeasured(r.ctx, r.m.ID, r.now, values); err != nil {
		return err
	}
	since := map[string]time.Time{}
	for _, v := range values {
		why, details := broken(c, v.Value, before[v.Subject], r.now, window)
		if why == "" {
			continue
		}
		since[v.Subject] = r.now
		if t, ok := r.mem.since[v.Subject]; ok {
			since[v.Subject] = t
		}
		if r.now.Sub(since[v.Subject]) < time.Duration(c.For)*time.Minute {
			continue
		}
		title := number(v.Value) + " " + units[metric] + ", " + why
		if v.Subject != "" {
			title = v.Subject + " has " + title
		}
		details["metric"], details["value"], details["query"] = c.Metric, v.Value, c.Query
		if v.Subject != "" {
			details[c.Per] = v.Subject
		}
		r.add(title, "", "", "", details, v.Subject)
	}
	r.mem.since = since
	r.found = r.found[:min(len(r.found), 10*maxFindings)]
	return nil
}

// broken says which limit a value breaks.
func broken(c *metastore.MonitorConfig, v float64, p *routestore.Past, now time.Time, window time.Duration) (string, map[string]any) {
	d := map[string]any{}
	if c.Below != nil && v < *c.Below {
		d["limit"] = *c.Below
		return "below " + number(*c.Below), d
	}
	if c.Above != nil && v > *c.Above {
		d["limit"] = *c.Above
		return "above " + number(*c.Above), d
	}
	// Right after the start there is nothing old enough to compare with.
	if window == 0 || p == nil || p.Since.Unix() <= 0 || now.Sub(p.Since) < window*4/5 || p.Then <= 0 {
		return "", d
	}
	d["before"] = p.Then
	change := (v - p.Then) / p.Then * 100
	ago := fmt.Sprintf("%d minutes ago", int(window.Minutes()))
	if c.DropsPercent > 0 && -change >= c.DropsPercent {
		return fmt.Sprintf("down %s%% from %s %s", number(-change), number(p.Then), ago), d
	}
	if c.RisesPercent > 0 && change >= c.RisesPercent {
		return fmt.Sprintf("up %s%% from %s %s", number(change), number(p.Then), ago), d
	}
	return "", d
}

var attributeNames = map[string]string{
	"as_path": "AS path", "origin_as": "origin AS", "next_hop": "next hop", "local_pref": "local preference", "med": "MED", "origin": "origin code",
	"communities": "communities", "route_targets": "route targets", "labels": "labels",
}

func or(v, instead string) string {
	if v == "" {
		return instead
	}
	return v
}

func routers(n int) string {
	if n == 1 {
		return "1 router"
	}
	return strconv.Itoa(n) + " routers"
}

// difference is one change of one destination, whoever saw it.
type difference struct {
	family, rd, nlri, what, from, to string
}

func (r *run) change() error {
	to := r.now.Add(-settle)
	from := r.mem.at.Add(-settle)
	if r.mem.at.IsZero() {
		// Watching starts now. What happened before, nobody asked about.
		return nil
	}
	if oldest := to.Add(-maxBacklog); from.Before(oldest) {
		from = oldest
	}
	f, after, err := r.filter(time.Time{})
	if err != nil {
		return err
	}
	// What collectors held back during an outage lies further back.
	if from, err = r.routes.Earliest(r.ctx, f, from, to); err != nil {
		return err
	}
	_, before, err := r.filter(from)
	if err != nil {
		return err
	}
	attributes := slices.DeleteFunc(slices.Clone(r.m.Config.Attributes), func(a string) bool { return a == Presence })
	shifts, err := r.routes.Shifts(r.ctx, f, attributes, from, to, before, after, maxShifts)
	if err != nil {
		return err
	}
	presence := slices.Contains(r.m.Config.Attributes, Presence)
	seen := map[difference]map[string]bool{}
	var order []difference
	note := func(d difference, router string) {
		if seen[d] == nil {
			seen[d] = map[string]bool{}
			order = append(order, d)
		}
		seen[d][router] = true
	}
	for i := range shifts {
		s := &shifts[i]
		d := difference{family: s.Family, rd: s.RD, nlri: s.NLRI}
		if s.Was != s.Is {
			if presence {
				d.what, d.to = Presence, "appeared"
				if s.Was {
					d.to = "disappeared"
				}
				note(d, s.RouterName)
			}
			continue
		}
		for j, a := range attributes {
			if s.Old[j] != s.New[j] {
				d.what, d.from, d.to = a, s.Old[j], s.New[j]
				note(d, s.RouterName)
			}
		}
	}
	order = slices.DeleteFunc(order, func(d difference) bool { return len(seen[d]) < r.m.Config.MinRouters })
	slices.SortStableFunc(order, func(a, b difference) int { return len(seen[b]) - len(seen[a]) })
	for _, d := range order[:min(len(order), maxFindings)] {
		who := make([]string, 0, len(seen[d]))
		for name := range seen[d] {
			who = append(who, name)
		}
		slices.Sort(who)
		title := fmt.Sprintf("%s %s on %s", d.nlri, d.to, routers(len(who)))
		if d.what != Presence {
			title = fmt.Sprintf("%s of %s changed from %s to %s on %s", attributeNames[d.what], d.nlri, or(d.from, "none"), or(d.to, "none"), routers(len(who)))
		}
		r.add(title, d.family, d.rd, d.nlri, map[string]any{"attribute": d.what, "from": d.from, "to": d.to, "routers": who[:min(len(who), 20)], "router_count": len(who)},
			d.family, d.rd, d.nlri, d.what, d.to)
	}
	if rest := len(order) - maxFindings; rest > 0 {
		r.add(fmt.Sprintf("%d more changes at the same time", rest), "", "", "", map[string]any{"changes": len(order)}, "more")
	}
	return nil
}

func (r *run) expect() error {
	f, standby, err := r.filter(time.Time{})
	if err != nil {
		return err
	}
	must, err := search.Parse(r.m.Config.Must, r.names)
	if err != nil {
		return err
	}
	f.Skip = standby
	es, err := r.routes.Exceptions(r.ctx, f, must, maxFindings)
	if err != nil {
		return err
	}
	for i := range es {
		e := &es[i]
		r.add(fmt.Sprintf("%s does not match %s on %s", e.NLRI, r.m.Config.Must, routers(int(e.Count))), e.Family, e.RD, e.NLRI, //nolint:gosec // a count of routers
			map[string]any{"must": r.m.Config.Must, "routers": e.Routers, "router_count": e.Count, "as_path": e.ASPath, "next_hop": e.NextHop}, e.Family, e.RD, e.NLRI)
	}
	return nil
}

func (r *run) public() error {
	c := &r.m.Config
	if r.out == nil {
		return bad("This server has no outside sources.")
	}
	if err := r.recall(); err != nil {
		return err
	}
	trouble := r.networks()
	if err := r.heard(); err != nil {
		return err
	}
	fresh, err := r.look()
	if err != nil {
		return err
	}
	following := r.out.Following(r.ctx, r.prefixes())
	for _, p := range r.mem.ordered() {
		answers := r.mem.looked[p].answers
		asked := false
		for i := range answers {
			a := &answers[i]
			if a.State == sources.Refused && slices.Contains(c.Prefixes, p) {
				trouble = bad("%s may not be looked up outside: %s", p, a.Problem)
			}
			if a.State != sources.Answered || !a.Prefix.Routing {
				continue
			}
			asked = true
			r.outside(p, a, fresh[p])
		}
		if !asked && !following && trouble == nil {
			trouble = bad("No outside source answered. Turn one on that knows public routes, or check its state.")
		}
	}
	return trouble
}

// numbers reads a printed path. Sets name no single AS and are left out.
func numbers(path string) (out []uint32) {
	for f := range strings.FieldsSeq(path) {
		if n, err := strconv.ParseUint(f, 10, 32); err == nil {
			out = append(out, uint32(n))
		}
	}
	return out
}

// outside compares what one source sees with what should be. An answer counts
// until the next one, but is measured only once.
func (r *run) outside(p netip.Prefix, a *sources.SourceAnswer, fresh bool) {
	c, x := &r.m.Config, a.Prefix
	if x.Total > 0 && fresh {
		r.live.mu.Lock()
		r.live.peers = x.Total
		r.live.mu.Unlock()
		// The course of this is the timeline of the prefix as the world sees it.
		if err := r.routes.SaveMeasured(r.ctx, r.m.ID, r.now, []routestore.Measured{{Subject: p.String(), Value: share(x)}}); err != nil {
			r.log.Warn("could not store the visibility", "prefix", p, "error", err)
		}
	}
	upstreams := map[uint32]int{}
	for _, y := range x.Paths {
		if what, asn := judge(c, numbers(y.ASPath)); what == "upstream" {
			upstreams[asn]++
		}
	}
	for asn, n := range upstreams {
		if n >= c.MinVantagePoints {
			r.add(fmt.Sprintf("%s leaves through AS%d, seen by %s", x.Prefix, asn, a.Title), "", "", p.String(),
				map[string]any{"source": a.Source, "upstream": asn, "expected": c.Upstreams, "paths": n}, a.Source, "upstream", p.String(), strconv.FormatUint(uint64(asn), 10))
		}
	}
	if len(c.Origins) > 0 {
		for _, o := range x.Origins {
			if !slices.Contains(c.Origins, o.ASN) {
				r.add(fmt.Sprintf("AS%d announces %s, seen by %s", o.ASN, x.Prefix, a.Title), "", "", p.String(),
					map[string]any{"source": a.Source, "origin": o.ASN, "expected": c.Origins}, a.Source, "origin", x.Prefix.String(), strconv.FormatUint(uint64(o.ASN), 10))
			}
		}
		for _, m := range x.MoreSpecific {
			if !slices.Contains(c.Origins, m.ASN) {
				r.add(fmt.Sprintf("AS%d announces %s inside %s, seen by %s", m.ASN, m.Prefix, p, a.Title), "", "", m.Prefix.String(),
					map[string]any{"source": a.Source, "origin": m.ASN, "expected": c.Origins, "covering_prefix": p}, a.Source, "specific", m.Prefix.String(), strconv.FormatUint(uint64(m.ASN), 10))
			}
		}
	}
	if x.Total > 0 && c.MinVisibility > 0 {
		if v := share(x); v < c.MinVisibility {
			r.add(fmt.Sprintf("only %s%% of %s vantage points see %s", number(v), a.Title, p), "", "", p.String(),
				map[string]any{"source": a.Source, "seeing": x.Seeing, "total": x.Total, "limit": c.MinVisibility}, a.Source, "visibility", p.String())
		}
	}
}
