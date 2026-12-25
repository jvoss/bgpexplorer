package alert

import (
	"context"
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
	if r.Source == SourceAnomaly {
		if err := d.release(ctx, r, dest, target, name, limit, quiet); err != nil {
			return err
		}
	}
	for range maxPages {
		events, at, id, more, err := d.next(ctx, r, now, limit)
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
		if err := d.meta.AdvanceAlertRule(ctx, r, at, id, len(events), logged(name, events)); err != nil {
			return err
		}
		r.CursorAt, r.CursorID = at, id
		if !more {
			return nil
		}
	}
	return nil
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
func (d *Dispatcher) next(ctx context.Context, r *metastore.AlertRule, now time.Time, limit int) (events []Event, at time.Time, id uint64, more bool, err error) {
	switch r.Source {
	case SourceAnomaly:
		as, err := d.meta.AnomalyEventsAfter(ctx, r.CursorID, limit)
		id = r.CursorID
		for i := range as {
			a := &as[i]
			id = uint64(a.EventID) //nolint:gosec // a serial number
			if matchAnomaly(&r.Selector, a) {
				status := StatusFiring
				if a.EventStatus == "resolved" {
					status = StatusResolved
				}
				events = append(events, Event{ID: "anomaly-" + strconv.FormatInt(a.EventID, 10), Type: "anomaly." + a.EventStatus, Time: a.LastSeen,
					Title: anomalyTitle(a), Rule: r.Name, Status: status, Severity: a.Severity, Data: &a.Anomaly, About: a.Fingerprint})
			}
		}
		return events, r.CursorAt, id, len(as) == limit, err
	case SourceSession:
		ps, err := d.meta.PeerEventsAfter(ctx, r.CursorID, limit)
		id = r.CursorID
		for i := range ps {
			p := &ps[i]
			id = uint64(p.ID) //nolint:gosec // a serial number
			status, severity := StatusFiring, "warning"
			state, title := "down", "Session with "+p.RouterName+" went down"
			if p.Up {
				status = StatusResolved
				state, title = "up", "Session with "+p.RouterName+" came up"
			}
			if p.Reason != "" {
				title += ": " + p.Reason
			}
			if matches(r.Selector.Events, state) && matches(r.Selector.Routers, p.RouterName) {
				events = append(events, Event{ID: "session-" + strconv.FormatInt(p.ID, 10), Type: "session." + state, Time: p.Time,
					Title: title, Rule: r.Name, Status: status, Severity: severity, Data: p, About: p.Collector + "/" + p.PeerID})
			}
		}
		return events, r.CursorAt, id, len(ps) == limit, err
	}
	return d.nextRoutes(ctx, r, now, limit)
}

func (d *Dispatcher) nextRoutes(ctx context.Context, r *metastore.AlertRule, now time.Time, limit int) (events []Event, at time.Time, id uint64, more bool, err error) {
	f, err := search.Parse(r.Selector.Query, search.Catalog(ctx, d.meta))
	if err != nil {
		return nil, at, 0, false, err
	}
	pos := routestore.Position{At: r.CursorAt, Seq: r.CursorID}
	if oldest := now.Add(-maxBacklog); pos.At.Before(oldest) {
		d.log.Warn("alert rule fell too far behind, skipping ahead", "rule", r.Name, "from", pos.At, "to", oldest)
		pos = routestore.Position{At: oldest}
	}
	until := now.Add(-settle).Truncate(time.Microsecond)
	if !until.After(pos.At) {
		return nil, r.CursorAt, r.CursorID, false, nil
	}
	rs, next, err := d.routes.Follow(ctx, f, pos, until, limit)
	if err != nil {
		return nil, at, 0, false, errors.New("could not search route changes; narrow the query")
	}
	for i := range rs {
		x := &rs[i]
		if matches(r.Selector.Events, x.Kind) {
			events = append(events, Event{ID: fmt.Sprintf("route-%s-%s", x.Collector, x.ID), Type: "route." + x.Kind, Time: x.Time,
				Title: routeTitle(x), Rule: r.Name, Status: StatusEvent, Severity: "info", Data: x, About: x.Family + "|" + x.RD + "|" + x.NLRI})
		}
	}
	return events, next.At, next.Seq, len(rs) == limit, nil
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
