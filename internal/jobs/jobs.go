// Package jobs runs periodic maintenance in the one replica that leads.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

const (
	// staleGrace is how long routes of an earlier session survive a peer that
	// never sends End-of-RIB, or a collector that comes back without the peer.
	staleGrace     = 5 * time.Minute
	keyframePeriod = 24 * time.Hour
)

// Runner owns the periodic work.
type Runner struct {
	Routes    *routestore.Store
	Meta      *metastore.Store
	Detector  *detect.Detector
	Alerts    *alert.Dispatcher
	Retention time.Duration
	Log       *slog.Logger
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
	every := func(name string, d time.Duration, f func(context.Context, time.Time) error) {
		g.Go(func() error {
			t := time.NewTicker(d)
			defer t.Stop()
			for {
				if err := f(ctx, time.Now()); err != nil && ctx.Err() == nil {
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
	every("sample table sizes", time.Minute, r.Routes.SampleCounts)
	every("sweep stale routes", time.Minute, r.SweepStale)
	every("detect anomalies", 30*time.Second, r.Detector.Run)
	every("send alerts", 5*time.Second, r.Alerts.Run)
	every("keyframe", 10*time.Minute, r.Keyframe)
	every("compact", 24*time.Hour, func(ctx context.Context, _ time.Time) error { return r.Routes.Compact(ctx) })
	every("prune", time.Hour, func(ctx context.Context, _ time.Time) error { return r.Meta.Prune(ctx, r.Retention) })
	_ = g.Wait()
}

// SweepStale withdraws routes that no live session vouches for.
func (r *Runner) SweepStale(ctx context.Context, now time.Time) error {
	unsynced, orphaned, err := r.Meta.Stale(ctx, staleGrace)
	if err != nil {
		return err
	}
	seq := uint64(now.UnixNano())
	for i := range orphaned {
		p := &orphaned[i]
		if err := r.Routes.Sweep(ctx, p.Collector, p.ID, "", uint64(p.SessionID)+1, seq); err != nil { //nolint:gosec // after 1970
			return err
		}
		if err := r.Meta.PeerDown(ctx, p, now, "did not return after the collector restarted"); err != nil {
			return err
		}
	}
	for i := range unsynced {
		p := &unsynced[i]
		if err := r.Routes.Sweep(ctx, p.Collector, p.ID, "", uint64(p.SessionID), seq); err != nil { //nolint:gosec // after 1970
			return err
		}
		if err := r.Meta.PeerSynced(ctx, p.Collector, p.ID, p.SessionID); err != nil {
			return err
		}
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
	if err := r.Routes.Keyframe(ctx, now); err != nil {
		return err
	}
	r.Log.Info("wrote keyframe", "took", time.Since(start).Round(time.Millisecond))
	return nil
}
