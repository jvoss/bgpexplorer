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
	var held, over []int64
	out := events[:0:0]
	for i := range events {
		switch x := events[i].Data.(type) {
		case *metastore.PeerEvent:
			if len(quiet.now) > 0 && quiet.covers([]string{x.RouterName}) {
				continue
			}
		case *metastore.Anomaly:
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

// release sends what was held and is still wrong after the work.
func (d *Dispatcher) release(ctx context.Context, r *metastore.AlertRule, dest *metastore.AlertDestination, target *Target, name string, limit int, quiet *planned) error {
	as, err := d.meta.HeldAlerts(ctx, r.ID, 1000)
	if err != nil {
		return err
	}
	var events []Event
	for i := range as {
		if a := &as[i]; !quiet.anomaly(a) {
			events = append(events, Event{ID: fmt.Sprintf("held-%d-%d", r.ID, a.ID), Type: "anomaly.open", Time: a.LastSeen,
				Title: a.Title, Rule: r.Name, Status: StatusFiring, Severity: a.Severity, Data: a, About: a.Fingerprint})
		}
	}
	for part := range slices.Chunk(events, limit) {
		if dest != nil {
			if err := d.sender.Send(ctx, dest.Kind, target, part); err != nil {
				return err
			}
		}
		ids := make([]int64, len(part))
		for i := range part {
			if a, ok := part[i].Data.(*metastore.Anomaly); ok {
				ids[i] = a.ID
			}
		}
		if _, err := d.meta.ReleaseAlerts(ctx, r.ID, ids); err != nil {
			return err
		}
		if err := d.meta.AdvanceAlertRule(ctx, r, r.CursorAt, r.CursorID, len(part), logged(name, part)); err != nil {
			return err
		}
	}
	return nil
}
