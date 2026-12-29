// Package jobs runs periodic maintenance in the one replica that leads.
package jobs

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/monitor"
	"github.com/jvoss/bgpexplorer/internal/netbox"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

const (
	// staleGrace is how long routes of an earlier session survive a peer that
	// never sends End-of-RIB, or a collector that comes back without the peer.
	staleGrace     = 5 * time.Minute
	keyframePeriod = 24 * time.Hour
	// jobTimeout keeps a database that hangs from stopping a job for good.
	jobTimeout = 15 * time.Minute
	// tableTimeout is for jobs that copy the whole live table. Those take an
	// hour or more with a billion routes, and must end before the next day's.
	tableTimeout = 12 * time.Hour
)

// Runner owns the periodic work.
type Runner struct {
	Routes    *routestore.Store
	Meta      *metastore.Store
	Detector  *detect.Detector
	Monitors  *monitor.Runner
	Alerts    *alert.Dispatcher
	NetBox    *netbox.Client
	Retention routestore.Retention
	// Days to keep the audit log, and unused accounts of an identity provider.
	AuditDays, UnusedDays int
	// Grace overrides how long to wait before recording a new speaker.
	Grace time.Duration
	// Stale overrides how long a session may take to come back or complete.
	Stale time.Duration
	Log   *slog.Logger
	// Stats may be nil.
	Stats *Stats
}

// Run leads when it can and works until the context ends.
func (r *Runner) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := r.Meta.Lead(ctx, r.work); err != nil && ctx.Err() == nil {
			r.Log.Error("leadership lost", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
	return nil
}

func (r *Runner) work(ctx context.Context) {
	r.Log.Info("running periodic jobs")
	var g errgroup.Group
	within := func(limit time.Duration, name string, d time.Duration, f func(context.Context, time.Time) error) {
		g.Go(func() error {
			t := time.NewTicker(d)
			defer t.Stop()
			for {
				err := obs.Try(func() error {
					jctx, cancel := context.WithTimeout(ctx, limit)
					defer cancel()
					return f(jctx, time.Now())
				})
				if err != nil && ctx.Err() == nil {
					r.Log.Error("job failed", "job", name, "error", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-t.C:
				}
			}
		})
	}
	every := func(name string, d time.Duration, f func(context.Context, time.Time) error) {
		within(jobTimeout, name, d, f)
	}
	if r.Stats != nil {
		defer r.Stats.clear() // The next leader reports from here on.
		every("measure", 30*time.Second, r.measure)
	}
	keeper := &summary.Keeper{Routes: r.Routes, Views: r.standbys, Own: func(ctx context.Context) ([]routestore.ASNs, error) { return detect.OwnNetworks(ctx, r.Meta) }}
	every("prepare summaries", 5*time.Second, keeper.Run)
	every("sample table sizes", time.Minute, r.sample)
	every("choose speakers", 5*time.Second, r.Speakers)
	every("sweep stale routes", time.Minute, r.SweepStale)
	every("withdraw routes", 2*time.Second, r.Withdraw)
	every("check tables", time.Minute, r.VerifyTables)
	every("detect anomalies", 30*time.Second, r.Detector.Run)
	every("run monitors", time.Minute, r.Monitors.Run)
	g.Go(func() error { obs.Keep(ctx, r.Log, "live feed", r.Monitors.Follow); return nil })
	every("send alerts", 5*time.Second, r.Alerts.Run)
	every("name routers", 5*time.Second, r.Rename)
	every("place routers", time.Minute, func(ctx context.Context, now time.Time) error { return r.NetBox.Sync(ctx, r.Meta, now, false) })
	within(tableTimeout, "keyframe", 10*time.Minute, r.Keyframe)
	within(tableTimeout, "compact", 24*time.Hour, func(ctx context.Context, _ time.Time) error { return r.Routes.Compact(ctx) })
	every("prune", time.Hour, r.prune)
	_ = g.Wait()
}

// nameDelay is by when every server gives new routes a new name.
const nameDelay = 3 * ingest.NamesTTL

// Rename brings the names that people gave to the routes stored before. It
// comes once at once, and once more when nothing arrives under the old name.
func (r *Runner) Rename(ctx context.Context, now time.Time) error {
	ns, err := r.Meta.Renamed(ctx)
	if err != nil {
		return err
	}
	names := make([]routestore.Name, len(ns))
	for i, n := range ns {
		names[i] = routestore.Name(n)
	}
	if err := r.Routes.Rename(ctx, names); err != nil {
		return err
	}
	return r.Meta.RenameDone(ctx, now.Add(-nameDelay))
}

// SweepStale ends sessions that no collector vouches for, and withdraws what
// remains of earlier ones.
func (r *Runner) SweepStale(ctx context.Context, now time.Time) error {
	unsynced, orphaned, err := r.Meta.Stale(ctx, cmp.Or(r.Stale, staleGrace))
	if err != nil || len(unsynced)+len(orphaned) == 0 {
		return err
	}
	cs, err := r.Meta.Collectors(ctx)
	if err != nil {
		return err
	}
	boots := map[string]int64{}
	for i := range cs {
		boots[cs[i].ID] = cs[i].BootID
	}
	// The withdrawals carry the time at which the session or the collector
	// started, not now. Whatever a collector still has to send of that session
	// is newer, and must not lose against them.
	for i := range orphaned {
		p := &orphaned[i]
		if err := r.Meta.QueueSweep(ctx, &metastore.Sweep{Collector: p.Collector, PeerID: p.ID, Before: p.TableID + 1, Seq: boots[p.Collector]}, false); err != nil {
			return err
		}
		if err := r.Routes.SaveSizes(ctx, p.Collector, uint64(now.UnixNano()), []routestore.Size{{PeerID: p.ID}}); err != nil {
			return err
		}
		if p.HeldSince != nil { // Its end is known already.
			if err := r.Meta.TableLost(ctx, p); err != nil {
				return err
			}
			continue
		}
		if err := r.Meta.PeerDown(ctx, p, now, "did not return after the collector restarted"); err != nil {
			return err
		}
	}
	for i := range unsynced {
		p := &unsynced[i]
		if err := r.Meta.QueueSweep(ctx, &metastore.Sweep{Collector: p.Collector, PeerID: p.ID, Before: p.TableID, Seq: p.TableID}, true); err != nil {
			return err
		}
		if err := r.Meta.PeerSynced(ctx, p.Collector, p.ID, p.SessionID, now); err != nil {
			return err
		}
	}
	return nil
}

// maxSweeps is how many sessions are cleaned up in one statement.
const maxSweeps = 2000

// One statement withdraws so many lists of missing routes, and not many more
// routes than that. It reads the whole live table, however short the lists are.
const (
	maxMissing       = maxSweeps
	maxMissingRoutes = 1_000_000
)

// Withdraw withdraws the routes of sessions that have ended, and those of
// collectors that were revoked or removed.
func (r *Runner) Withdraw(ctx context.Context, _ time.Time) error {
	ps, err := r.Meta.StartPurges(ctx)
	if err != nil {
		return err
	}
	for i := range ps {
		p := &ps[i]
		if err := r.Routes.Purge(ctx, p.Collector, p.Covered, p.Asked); err != nil {
			return err
		}
		if err := r.Meta.PurgeDone(ctx, p); err != nil {
			return err
		}
	}
	for {
		more, err := r.withdrawMissing(ctx)
		// Sessions that ended do not wait until all lists are done.
		if err := errors.Join(r.sweep(ctx), err); err != nil || !more {
			return err
		}
	}
}

func (r *Runner) sweep(ctx context.Context) error {
	for {
		ws, err := r.Meta.Sweeps(ctx, maxSweeps)
		if err != nil || len(ws) == 0 {
			return err
		}
		var some, covered, gone []routestore.Sweep
		since := time.Now()
		for i := range ws {
			w := &ws[i]
			x := routestore.Sweep{Collector: w.Collector, PeerID: w.PeerID, Family: w.Family, Before: uint64(w.Before), Seq: uint64(w.Seq), Gone: w.Gone()} //nolint:gosec // after 1970
			if w.Covered {
				covered = append(covered, x)
			} else {
				some = append(some, x)
				if x.Gone && w.LostAt != nil {
					gone, since = append(gone, x), earlier(since, *w.LostAt)
				}
			}
		}
		if err := errors.Join(r.Routes.Sweep(ctx, some, false), r.Routes.Sweep(ctx, covered, true)); err != nil {
			return err
		}
		// After the others, which may be about the end of the same session.
		if err := r.Routes.Gone(ctx, gone, since.Add(-routestore.ClockSlack)); err != nil {
			return err
		}
		if err := r.Meta.SweepsDone(ctx, ws); err != nil || len(ws) < maxSweeps {
			return err
		}
	}
}

// withdrawMissing withdraws routes of kept tables that did not return, and says
// whether there may be more.
func (r *Runner) withdrawMissing(ctx context.Context) (bool, error) {
	ms, err := r.Meta.Missing(ctx, maxMissing, maxMissingRoutes)
	if err != nil || len(ms) == 0 {
		return false, err
	}
	var some, covered []routestore.Missing
	for i := range ms {
		m := &ms[i]
		x := routestore.Missing{Collector: m.Collector, PeerID: m.PeerID, Seq: uint64(m.Seq), Keys: m.Keys} //nolint:gosec // after 1970
		if m.Covered {
			covered = append(covered, x)
		} else {
			some = append(some, x)
		}
	}
	if err := errors.Join(r.Routes.Missing(ctx, some, false), r.Routes.Missing(ctx, covered, true)); err != nil {
		return false, err
	}
	return true, r.Meta.MissingDone(ctx, ms)
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

func (r *Runner) prune(ctx context.Context, now time.Time) error {
	cut, err := r.Routes.Thin(ctx, now, r.Retention)
	if !cut.IsZero() {
		r.Log.Warn("history reached its disk budget, dropped the oldest part", "oldest", cut)
	}
	return errors.Join(err, r.Meta.Prune(ctx, time.Duration(r.Retention.Days+8)*24*time.Hour), r.Meta.Forget(ctx, days(r.AuditDays), days(r.UnusedDays)))
}

func (r *Runner) sample(ctx context.Context, now time.Time) error {
	vs, err := r.standbys(ctx)
	if err != nil {
		return err
	}
	return r.Routes.SampleCounts(ctx, now, vs)
}

func (r *Runner) standbys(ctx context.Context) ([]routestore.View, error) {
	cs, err := r.Meta.Standbys(ctx, time.Time{})
	vs := make([]routestore.View, len(cs))
	for i, c := range cs {
		vs[i] = routestore.View(c)
	}
	return vs, err
}

// handoverGrace is long enough for every server to notice a new speaker and
// write its changes to history, so that the copy made then leaves no gap.
const handoverGrace = 2 * ingest.StandbyTTL

// Speakers replaces speakers that no longer see their view and brings history
// up to date with the new ones.
func (r *Runner) Speakers(ctx context.Context, _ time.Time) error {
	if err := r.Meta.Elect(ctx); err != nil {
		return err
	}
	hs, err := r.Meta.Handovers(ctx, cmp.Or(r.Grace, handoverGrace))
	if err != nil {
		return err
	}
	ts := make([]routestore.Takeover, len(hs))
	for i := range hs {
		ts[i] = routestore.Takeover{View: routestore.View{Collector: hs[i].Collector, PeerID: hs[i].PeerID}, Since: hs[i].Since}
	}
	if err := r.Routes.Handover(ctx, ts); err != nil {
		return err
	}
	for i := range hs {
		h := &hs[i]
		if err := r.Meta.HandoverDone(ctx, h); err != nil {
			return err
		}
		r.Log.Info("another collector now records a router", "collector", h.Collector, "peer", h.PeerID)
	}
	return nil
}

// Keyframe cuts a keyframe on the first pass of each UTC day. Tying it to the
// day keeps every daily partition usable by itself.
func (r *Runner) Keyframe(ctx context.Context, now time.Time) error {
	last, err := r.Routes.LastKeyframe(ctx)
	if err != nil {
		return err
	}
	if !last.UTC().Truncate(keyframePeriod).Before(now.UTC().Truncate(keyframePeriod)) {
		return nil
	}
	start := time.Now()
	vs, err := r.standbys(ctx)
	if err != nil {
		return err
	}
	if err := r.Routes.Keyframe(ctx, now, vs); err != nil {
		return err
	}
	r.Log.Info("wrote keyframe", "took", time.Since(start).Round(time.Millisecond))
	return nil
}
