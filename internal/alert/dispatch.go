package alert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
)

// Sources of events.
const (
	SourceAnomaly = "anomaly"
	SourceSession = "session"
	SourceRoute   = "route"
)

var sourceEvents = map[string][]string{
	SourceAnomaly: {"open", "acknowledged", "resolved"},
	SourceSession: {"up", "down"},
	SourceRoute:   {"announce", "withdraw"},
}

const (
	webhookBatch = 100
	kafkaBatch   = 1000
	singleBatch  = 20  // Receivers that take one event for each request.
	maxLogged    = 200 // Of one batch. A busy route rule must not fill the page.
	maxPages     = 20  // Per rule and pass, so that one busy rule leaves room for others.
	maxBacklog   = 24 * time.Hour
	maxDelay     = 10 * time.Minute
	settle       = 3 * time.Second // Inserts become visible slightly after their timestamp.
)

// Dispatcher runs the rules.
type Dispatcher struct {
	routes *routestore.Store
	meta   *metastore.Store
	box    *Box
	sender *Sender
	log    *slog.Logger
	sent   *prometheus.CounterVec
}

// NewDispatcher returns a dispatcher.
func NewDispatcher(r *routestore.Store, m *metastore.Store, b *Box, s *Sender, reg prometheus.Registerer, log *slog.Logger) *Dispatcher {
	d := &Dispatcher{routes: r, meta: m, box: b, sender: s, log: log,
		sent: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bgpx_alert_deliveries_total", Help: "Alert deliveries by result."}, []string{"result"})}
	reg.MustRegister(d.sent)
	return d
}

// CheckRule validates a rule.
func CheckRule(r *metastore.AlertRule, names search.Lookup) error {
	known := sourceEvents[r.Source]
	if known == nil {
		return bad("The source must be anomaly, session or route.")
	}
	for _, e := range r.Selector.Events {
		if !slices.Contains(known, e) {
			return bad("%q is not an event of this source. Use %s.", e, strings.Join(known, ", "))
		}
	}
	if r.Source != SourceRoute {
		return nil
	}
	_, err := search.Parse(r.Selector.Query, names)
	return err
}

// Run makes one pass over the rules that are due.
func (d *Dispatcher) Run(ctx context.Context, now time.Time) error {
	rules, err := d.meta.AlertRules(ctx)
	if err != nil {
		return err
	}
	dests, err := d.meta.AlertDestinations(ctx)
	if err != nil {
		return err
	}
	// Before the rules, so that one that is on again opens its alerts last.
	if err := d.closeAlerts(ctx, dests); err != nil {
		return err
	}
	quiet, err := d.quiet(ctx, now)
	if err != nil {
		return err
	}
	var g errgroup.Group
	g.SetLimit(4)
	for i := range rules {
		r := &rules[i]
		if !r.Enabled || r.NextAttempt.After(now) {
			continue
		}
		var dest *metastore.AlertDestination // None means that alerts show on the page only.
		if r.DestinationID != nil {
			at := slices.IndexFunc(dests, func(x metastore.AlertDestination) bool { return x.ID == *r.DestinationID })
			if at < 0 {
				continue // Created since the first query.
			}
			dest = &dests[at]
		}
		g.Go(func() error {
			if err := d.rule(ctx, r, dest, now, quiet); err != nil && ctx.Err() == nil {
				d.sent.WithLabelValues("failed").Inc()
				delay := min(5*time.Second<<min(r.Failures, 10), maxDelay)
				d.log.Warn("could not deliver alerts", "rule", r.Name, "error", err, "retry_in", delay)
				return d.meta.DelayAlertRule(ctx, r.ID, delay, err.Error())
			}
			return nil
		})
	}
	return g.Wait() //nolint:wrapcheck // wrapped by the store
}

func (d *Dispatcher) rule(ctx context.Context, r *metastore.AlertRule, dest *metastore.AlertDestination, now time.Time, quiet *planned) error {
	var target *Target
	limit, name := webhookBatch, ""
	if dest != nil {
		var err error
		if target, err = d.box.Open(dest.Name, dest.Config); err != nil {
			return err
		}
		name = dest.Name
		switch {
		case dest.Kind == Kafka:
			limit = kafkaBatch
		case formats[target.Format].single:
			limit = singleBatch
		}
	}
	if err := d.release(ctx, r, dest, target, name, limit, quiet); err != nil {
		return err
	}
	for range maxPages {
		events, to, more, err := d.next(ctx, r, now, limit)
		if err != nil {
			return err
		}
		if events, err = d.hold(ctx, r, events, quiet); err != nil {
			return err
		}
		if len(events) > 0 {
			if dest != nil {
				if err := d.sender.Send(ctx, dest.Kind, target, events); err != nil {
					return err
				}
			}
			d.sent.WithLabelValues("delivered").Add(float64(len(events)))
		}
		if err := d.meta.AdvanceAlertRule(ctx, r, to, len(events), logged(name, events), told(target, events)); err != nil {
			return err
		}
		r.Cursor = to
		if !more {
			return nil
		}
	}
	return nil
}

// told lists what a destination now has open or knows to be over, if it keeps
// track of that.
func told(t *Target, events []Event) []metastore.SentAlert {
	if t == nil || !formats[t.Format].tracks {
		return nil
	}
	var out []metastore.SentAlert
	for i := range events {
		e := &events[i]
		if e.Status == StatusEvent {
			continue // Ends by itself.
		}
		b, err := json.Marshal(e)
		if err != nil {
			continue // It was sent as JSON, so this cannot happen.
		}
		out = append(out, metastore.SentAlert{About: e.About, Event: b, Over: e.Status == StatusResolved})
	}
	return out
}

const (
	maxClosing = 500 // In one pass.
	closeAgain = time.Minute
)

// closeAlerts tells destinations that nobody watches any more what a rule opened
// there, because the rule was paused, deleted or changed.
func (d *Dispatcher) closeAlerts(ctx context.Context, dests []metastore.AlertDestination) error {
	all, err := d.meta.AlertsToClose(ctx, maxClosing)
	if err != nil {
		return err
	}
	of := map[int64][]metastore.SentAlert{}
	for i := range all {
		of[all[i].DestinationID] = append(of[all[i].DestinationID], all[i])
	}
	var g errgroup.Group
	g.SetLimit(4)
	for i := range dests {
		dest, as := &dests[i], of[dests[i].ID]
		if len(as) == 0 {
			continue
		}
		g.Go(func() error {
			if err := d.closeAt(ctx, dest, as); err != nil && ctx.Err() == nil {
				d.sent.WithLabelValues("failed").Inc()
				lost, late := d.meta.DelayClosing(ctx, dest.ID, closeAgain)
				d.log.Warn("could not close alerts", "destination", dest.Name, "error", err, "retry_in", closeAgain, "given_up", lost)
				return late
			}
			return nil
		})
	}
	return g.Wait() //nolint:wrapcheck // wrapped by the store
}

func (d *Dispatcher) closeAt(ctx context.Context, dest *metastore.AlertDestination, as []metastore.SentAlert) error {
	target, err := d.box.Open(dest.Name, dest.Config)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(as, singleBatch) {
		events := make([]Event, 0, len(part))
		for i := range part {
			e, err := ending(part[i].Event)
			if err != nil {
				return err
			}
			events = append(events, *e)
		}
		if err := d.sender.Send(ctx, dest.Kind, target, events); err != nil {
			return err
		}
		d.sent.WithLabelValues("delivered").Add(float64(len(events)))
		if err := d.meta.AlertsClosed(ctx, part); err != nil {
			return err
		}
	}
	return nil
}

// ending turns what was sent into its end. Receivers match the two by what they
// have in common, so everything but the state stays.
func ending(sent []byte) (*Event, error) {
	var e Event
	var data json.RawMessage
	e.Data = &data
	if err := json.Unmarshal(sent, &e); err != nil {
		return nil, fmt.Errorf("read a sent alert: %w", err)
	}
	e.Data = &metastore.PeerEvent{}
	if strings.HasPrefix(e.Type, SourceAnomaly+".") {
		e.Data = &metastore.Anomaly{}
	}
	if err := json.Unmarshal(data, e.Data); err != nil {
		return nil, fmt.Errorf("read a sent alert: %w", err)
	}
	e.ID, e.Status, e.Title, e.Time = "closed-"+e.ID, StatusResolved, "No longer watched: "+e.Title, time.Now()
	return &e, nil
}

// logged picks what the page shows.
func logged(dest string, events []Event) []metastore.AlertLogEntry {
	out := make([]metastore.AlertLogEntry, 0, min(len(events), maxLogged))
	for i := range events[:min(len(events), maxLogged)] {
		e := &events[i]
		l := metastore.AlertLogEntry{Destination: dest, Type: e.Type, Status: e.Status, Severity: e.Severity, Title: e.Title, Time: e.Time, About: e.About, Alike: e.Type}
		if a, ok := e.Data.(*metastore.Anomaly); ok {
			l.AnomalyID, l.Alike = a.ID, a.Kind
			if part := strings.SplitN(a.Fingerprint, "|", 3); len(part) == 3 && part[0] == "monitor" {
				l.Alike = "monitor|" + part[1]
			}
		}
		out = append(out, l)
	}
	return out
}

// next returns the matching events after the rule's cursor and the new cursor.
func (d *Dispatcher) next(ctx context.Context, r *metastore.AlertRule, now time.Time, limit int) (events []Event, to metastore.Cursor, more bool, err error) {
	to = r.Cursor
	switch r.Source {
	case SourceAnomaly:
		as, err := d.meta.AnomalyEventsAfter(ctx, r.CursorID, limit)
		for i := range as {
			a := &as[i]
			to.CursorID = uint64(a.EventID) //nolint:gosec // a serial number
			if matchAnomaly(&r.Selector, a) {
				status := StatusFiring
				if a.EventStatus == "resolved" {
					status = StatusResolved
				}
				events = append(events, Event{ID: "anomaly-" + strconv.FormatInt(a.EventID, 10), Type: "anomaly." + a.EventStatus, Time: a.LastSeen,
					Title: anomalyTitle(a), Rule: r.Name, Status: status, Severity: a.Severity, Data: &a.Anomaly, About: a.Fingerprint})
			}
		}
		return events, to, len(as) == limit, err
	case SourceSession:
		ps, err := d.meta.PeerEventsAfter(ctx, r.CursorID, limit)
		for i := range ps {
			p := &ps[i]
			to.CursorID = uint64(p.ID) //nolint:gosec // a serial number
			status, severity := StatusFiring, "warning"
			state, title := "down", p.Session()+" went down"
			if p.Up {
				status = StatusResolved
				state, title = "up", p.Session()+" came up"
			}
			if p.Reason != "" {
				title += ": " + p.Reason
			}
			if matches(r.Selector.Events, state) && matches(r.Selector.Routers, p.RouterName) {
				events = append(events, Event{ID: "session-" + strconv.FormatInt(p.ID, 10), Type: "session." + state, Time: p.Time,
					Title: title, Rule: r.Name, Status: status, Severity: severity, Data: p, About: p.Collector + "/" + p.PeerID})
			}
		}
		return events, to, len(ps) == limit, err
	}
	return d.nextRoutes(ctx, r, now, limit)
}

func (d *Dispatcher) nextRoutes(ctx context.Context, r *metastore.AlertRule, now time.Time, limit int) (events []Event, to metastore.Cursor, more bool, err error) {
	f, err := search.Parse(r.Selector.Query, search.Catalog(ctx, d.meta))
	if err != nil {
		return nil, to, false, err
	}
	pos := routestore.Position{At: r.CursorAt, Seq: r.CursorID, Key: r.CursorKey}
	if oldest := now.Add(-maxBacklog); pos.At.Before(oldest) {
		d.log.Warn("alert rule fell too far behind, skipping ahead", "rule", r.Name, "from", pos.At, "to", oldest)
		pos = routestore.Position{At: oldest}
	}
	until := now.Add(-settle).Truncate(time.Microsecond)
	if !until.After(pos.At) {
		return nil, r.Cursor, false, nil
	}
	kind := ""
	if len(r.Selector.Events) == 1 {
		kind = r.Selector.Events[0]
	}
	rs, next, more, err := d.routes.Follow(ctx, f, kind, pos, until, limit)
	if err != nil {
		return nil, to, false, errors.New("could not search route changes; narrow the query")
	}
	since, err := d.firstTables(ctx, rs)
	if err != nil {
		return nil, to, false, err
	}
	for i := range rs {
		x := &rs[i].Route
		// The first table of a router is not a change. One route in it that was not
		// there before is, when the router comes back.
		if at, ok := since[metastore.Copy{Collector: x.Collector, PeerID: x.PeerID}]; rs[i].First && x.Withdrawn == 0 && (!ok || !x.Time.After(at)) {
			continue
		}
		if matches(r.Selector.Events, x.Kind) && matches(r.Selector.Routers, x.RouterName) {
			events = append(events, Event{ID: fmt.Sprintf("route-%s-%s", x.Collector, x.ID), Type: "route." + x.Kind, Time: x.Time,
				Title: routeTitle(x), Rule: r.Name, Status: StatusEvent, Severity: "info", Data: x, About: x.Family + "|" + x.RD + "|" + x.NLRI})
		}
	}
	away, err := d.away(ctx, r, f, pos.At, next.At)
	return append(events, away...), metastore.Cursor{CursorAt: next.At, CursorID: next.Seq, CursorKey: next.Key}, more, err
}

// awayAfter is for how long a session has to be down before rules about routes
// say so. Until then, nobody needs to know: it may be back with the same routes.
// It takes longer when its collector keeps the routes for longer.
var awayAfter = 5 * time.Minute

// Gone is what a rule tells of a router that stays away.
type Gone struct {
	RouterName string    `json:"router_name"`
	Since      time.Time `json:"since"`
	Routes     uint64    `json:"routes" doc:"That match the rule"`
	Some       []string  `json:"some" doc:"At most ten of them"`
}

// away tells of routers whose time is up within a part of the rule's way, so
// that each is told once.
func (d *Dispatcher) away(ctx context.Context, r *metastore.AlertRule, f *routestore.Filter, after, until time.Time) ([]Event, error) {
	if !matches(r.Selector.Events, "withdraw") {
		return nil, nil
	}
	as, err := d.meta.Away(ctx, after, until, awayAfter)
	if err != nil {
		return nil, err
	}
	var views []routestore.View
	since, at, due := until, map[string]time.Time{}, map[string]time.Time{}
	for _, a := range as {
		if !matches(r.Selector.Routers, a.Router) {
			continue
		}
		views = append(views, routestore.View{Collector: a.Collector, PeerID: a.PeerID})
		if a.Since.Before(since) {
			since = a.Since
		}
		if x, ok := at[a.Router]; !ok || a.At.Before(x) {
			at[a.Router] = a.At
		}
		if a.Due.After(due[a.Router]) {
			due[a.Router] = a.Due
		}
	}
	left, err := d.routes.LeftBy(ctx, f, views, since.Add(-routestore.ClockSlack))
	if err != nil {
		return nil, errors.New("could not count the routes of a router that is away; narrow the query")
	}
	var events []Event
	for _, l := range left {
		g := &Gone{RouterName: l.Router, Since: at[l.Router], Routes: l.Routes, Some: l.Some}
		events = append(events, Event{ID: fmt.Sprintf("away-%d-%s-%d", r.ID, l.Router, g.Since.UnixMicro()), Type: "route.away", Time: due[l.Router],
			Title: awayTitle(g, due[l.Router].Sub(g.Since)), Rule: r.Name, Status: StatusEvent, Severity: "warning", Data: g, About: "away|" + l.Router})
	}
	return events, nil
}

func awayTitle(g *Gone, away time.Duration) string {
	long := fmt.Sprintf("%.0f minutes", away.Minutes())
	if away < 90*time.Second {
		long = fmt.Sprintf("%.0f seconds", away.Seconds())
	}
	what := fmt.Sprintf("%d routes that match", g.Routes)
	if g.Routes == 1 {
		what = "One route that matches"
	}
	t := fmt.Sprintf("%s has been away for %s. %s went with it: %s", g.RouterName, long, what, strings.Join(g.Some, ", "))
	if n := g.Routes - uint64(len(g.Some)); g.Routes > uint64(len(g.Some)) {
		t += fmt.Sprintf(" and %d more", n)
	}
	return t
}

// firstTables returns since when the tables are known that routes appeared in.
func (d *Dispatcher) firstTables(ctx context.Context, rs []routestore.Followed) (map[metastore.Copy]time.Time, error) {
	var of []metastore.Copy
	for i := range rs {
		if c := (metastore.Copy{Collector: rs[i].Collector, PeerID: rs[i].PeerID}); rs[i].First && !slices.Contains(of, c) {
			of = append(of, c)
		}
	}
	if len(of) == 0 {
		return nil, nil
	}
	return d.meta.FirstTables(ctx, of)
}

// matches reports whether v is in list, or list is empty.
func matches(list []string, v string) bool { return len(list) == 0 || slices.Contains(list, v) }

var severities = []string{"info", "warning", "critical"}

func matchAnomaly(s *metastore.Selector, a *metastore.AnomalyEvent) bool {
	if len(s.Monitors) > 0 && !slices.ContainsFunc(s.Monitors, func(id int64) bool { return strings.HasPrefix(a.Fingerprint, metastore.MonitorFingerprint(id)) }) {
		return false
	}
	return matches(s.Events, a.EventStatus) && matches(s.Kinds, a.Kind) &&
		slices.Index(severities, a.Severity) >= slices.Index(severities, s.MinSeverity)
}

func anomalyTitle(a *metastore.AnomalyEvent) string {
	switch a.EventStatus {
	case "resolved":
		return "Resolved: " + a.Title
	case "acknowledged":
		return "Acknowledged: " + a.Title
	default:
		return a.Title
	}
}

func routeTitle(r *routestore.Route) string {
	name := r.NLRI
	if r.RD != "" {
		name += " (RD " + r.RD + ")"
	}
	if r.Kind == "withdraw" {
		return r.RouterName + " withdrew " + name
	}
	t := r.RouterName + " announced " + name + " via " + r.NextHop
	if r.ASPath != "" {
		t += ", AS path " + r.ASPath
	}
	return t
}

// Test sends a sample to a destination.
func Test(ctx context.Context, b *Box, s *Sender, dest *metastore.AlertDestination) error {
	t, err := b.Open(dest.Name, dest.Config)
	if err != nil {
		return err
	}
	now := time.Now()
	sample := Event{ID: fmt.Sprintf("test-%d", now.UnixNano()), Type: "test", Time: now, Title: "Test alert from bgpexplorer", Status: StatusFiring,
		Severity: "info", Data: map[string]any{}, About: "test"}
	events := []Event{sample}
	if formats[t.Format].tracks {
		sample.Status, sample.Title = StatusResolved, "Test alert from bgpexplorer is over"
		if err := s.Send(ctx, dest.Kind, t, events); err != nil {
			return err
		}
		events = []Event{sample}
	}
	return s.Send(ctx, dest.Kind, t, events)
}
