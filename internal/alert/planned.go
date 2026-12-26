package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// planned knows which routers are being worked on.
type planned struct {
	now      []metastore.Maintenance
	location map[string]string // By router name.
	working  map[string]bool   // Routers named by the maintenance.
	name     map[string]string // By collector and peer.
}

// quiet collects the maintenance that goes on now.
func (d *Dispatcher) quiet(ctx context.Context, now time.Time) (*planned, error) {
	ms, err := d.meta.Maintenance(ctx, 0)
	if err != nil {
		return nil, err
	}
	p := &planned{location: map[string]string{}, working: map[string]bool{}, name: map[string]string{}}
	for i := range ms {
		if !ms[i].StartsAt.After(now) && ms[i].EndsAt.After(now) {
			p.now = append(p.now, ms[i])
		}
	}
	if len(p.now) == 0 {
		return p, nil
	}
	peers, err := d.meta.Peers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range peers {
		x := &peers[i]
		p.location[x.RouterName] = x.Location
		p.name[x.Collector+"/"+x.ID] = x.RouterName
		for k := range p.now {
			if slices.ContainsFunc(p.now[k].Routers, x.Is) {
				p.working[x.RouterName] = true
			}
		}
	}
	return p, nil
}

// covers reports whether one of the routers is being worked on.
func (p *planned) covers(routers []string) bool {
	return slices.ContainsFunc(p.now, func(m metastore.Maintenance) bool {
		if len(m.Routers) == 0 && len(m.Locations) == 0 {
			return true
		}
		return slices.ContainsFunc(routers, func(r string) bool {
			at := p.location[r]
			return p.working[r] || (at != "" && slices.Contains(m.Locations, at))
		})
	})
}

func (p *planned) anomaly(a *metastore.Anomaly) bool {
	if len(p.now) == 0 {
		return false
	}
	var d struct {
		Router  string   `json:"router"`
		Egress  string   `json:"egress"`
		Routers []string `json:"routers"`
	}
	_ = json.Unmarshal(a.Details, &d) // Not every kind names routers there.
	names := append([]string{d.Router, d.Egress, p.name[a.Collector+"/"+a.PeerID]}, d.Routers...)
	return p.covers(slices.DeleteFunc(names, func(n string) bool { return n == "" }))
}

// hold keeps back what happens during maintenance. Anomalies are remembered,
// because they may outlast it. The end of one that was held is not news.
func (d *Dispatcher) hold(ctx context.Context, r *metastore.AlertRule, events []Event, quiet *planned) ([]Event, error) {
	if len(events) == 0 {
		return events, nil
	}
	if r.Source == SourceSession {
		return d.holdSessions(ctx, r, events, quiet)
	}
	var held, over []int64
	out := events[:0:0]
	for i := range events {
		if x, ok := events[i].Data.(*metastore.Anomaly); ok {
			if events[i].Status == StatusResolved {
				over = append(over, x.ID)
			} else if quiet.anomaly(x) {
				held = append(held, x.ID)
				continue
			}
		}
		out = append(out, events[i])
	}
	if err := d.meta.HoldAlerts(ctx, r.ID, held); err != nil {
		return nil, err
	}
	was, err := d.meta.ReleaseAlerts(ctx, r.ID, over)
	return slices.DeleteFunc(out, func(e Event) bool {
		a, ok := e.Data.(*metastore.Anomaly)
		return ok && e.Status == StatusResolved && slices.Contains(was, a.ID)
	}), err
}

// holdSessions keeps back sessions that go down during maintenance. Nobody hears
// that such a session is back, but of one that went down before the work they do.
func (d *Dispatcher) holdSessions(ctx context.Context, r *metastore.AlertRule, events []Event, quiet *planned) ([]Event, error) {
	before, err := d.meta.HeldSessions(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	held := map[string]metastore.PeerEvent{}
	key := func(e *metastore.PeerEvent) string { return e.Collector + "/" + e.PeerID }
	for i := range before {
		held[key(&before[i])] = before[i]
	}
	var gone []metastore.PeerEvent
	out := events[:0:0]
	for i := range events {
		x, ok := events[i].Data.(*metastore.PeerEvent)
		if !ok {
			continue
		}
		_, was := held[key(x)]
		if !x.Up && len(quiet.now) > 0 && quiet.covers([]string{x.RouterName}) {
			held[key(x)] = *x
			continue
		}
		if was {
			delete(held, key(x))
			gone = append(gone, *x)
			if x.Up {
				continue
			}
		}
		out = append(out, events[i])
	}
	if err := d.meta.ReleaseSessions(ctx, r.ID, gone); err != nil {
		return nil, err
	}
	keep := make([]metastore.PeerEvent, 0, len(held))
	for _, e := range held {
		keep = append(keep, e)
	}
	return out, d.meta.HoldSessions(ctx, r.ID, keep)
}

// stillDown returns the held sessions that did not come back after the work.
func (d *Dispatcher) stillDown(ctx context.Context, r *metastore.AlertRule, quiet *planned) ([]Event, error) {
	held, err := d.meta.HeldSessions(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	var events []Event
	var back []metastore.PeerEvent
	for i := range held {
		switch x := &held[i]; {
		case len(quiet.now) > 0 && quiet.covers([]string{x.RouterName}):
		case !x.Up:
			events = append(events, Event{ID: fmt.Sprintf("held-%d-%s-%s-%d", r.ID, x.Collector, x.PeerID, x.Time.Unix()), Type: "session.down", Time: x.Time,
				Title: x.Session() + " did not come back after the maintenance", Rule: r.Name, Status: StatusFiring, Severity: "warning", Data: x, About: x.Collector + "/" + x.PeerID})
		case !matches(r.Selector.Events, "up"): // Otherwise its event is on the way.
			back = append(back, *x)
		}
	}
	return events, d.meta.ReleaseSessions(ctx, r.ID, back)
}

func (d *Dispatcher) stillOpen(ctx context.Context, r *metastore.AlertRule, quiet *planned) ([]Event, error) {
	as, err := d.meta.HeldAlerts(ctx, r.ID, 1000)
	var events []Event
	for i := range as {
		if a := &as[i]; !quiet.anomaly(a) {
			events = append(events, Event{ID: fmt.Sprintf("held-%d-%d", r.ID, a.ID), Type: "anomaly.open", Time: a.LastSeen,
				Title: a.Title, Rule: r.Name, Status: StatusFiring, Severity: a.Severity, Data: a, About: a.Fingerprint})
		}
	}
	return events, err
}

// release sends what was held and is still wrong after the work.
func (d *Dispatcher) release(ctx context.Context, r *metastore.AlertRule, dest *metastore.AlertDestination, target *Target, name string, limit int, quiet *planned) error {
	var events []Event
	var err error
	switch r.Source {
	case SourceAnomaly:
		events, err = d.stillOpen(ctx, r, quiet)
	case SourceSession:
		events, err = d.stillDown(ctx, r, quiet)
	}
	if err != nil {
		return err
	}
	for part := range slices.Chunk(events, limit) {
		if dest != nil {
			if err := d.sender.Send(ctx, dest.Kind, target, part); err != nil {
				return err
			}
		}
		var ids []int64
		var sessions []metastore.PeerEvent
		for i := range part {
			switch x := part[i].Data.(type) {
			case *metastore.Anomaly:
				ids = append(ids, x.ID)
			case *metastore.PeerEvent:
				sessions = append(sessions, *x)
			}
		}
		if err := d.meta.ReleaseSessions(ctx, r.ID, sessions); err != nil {
			return err
		}
		if _, err := d.meta.ReleaseAlerts(ctx, r.ID, ids); err != nil {
			return err
		}
		if err := d.meta.AdvanceAlertRule(ctx, r, r.Cursor, len(part), logged(name, part), told(target, part)); err != nil {
			return err
		}
	}
	return nil
}
