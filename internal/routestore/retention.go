package routestore

import (
	"context"
	"fmt"
	"time"
)

// Retention says how much history to keep.
type Retention struct {
	// Days is how far back the state at any moment can be shown.
	Days int
	// DailySnapshots is for how many days every daily snapshot stays. Older
	// ones are thinned to one a week. Snapshots cost far more than changes;
	// without a nearby one, looking at an old moment only takes longer.
	DailySnapshots int
	// StatsDays applies to churn, table sizes and known origins, which are tiny.
	StatsDays int
	// PublicDays applies to changes that vantage points outside reported.
	PublicDays int
	// MaxBytes, when set, drops the oldest history early to stay below it.
	MaxBytes uint64
}

func (s *Store) snapshots(ctx context.Context) ([]time.Time, error) {
	rows, err := fetch[struct {
		TS time.Time `ch:"ts"`
	}](ctx, s, "SELECT DISTINCT ts FROM keyframes ORDER BY ts", newQuery())
	ts := make([]time.Time, len(rows))
	for i := range rows {
		ts[i] = rows[i].TS
	}
	return ts, err
}

// Thin removes snapshots and history that the retention does not ask for, and
// reports the oldest moment that can still be shown when the disk budget
// shortened history.
func (s *Store) Thin(ctx context.Context, now time.Time, keep Retention) (cut time.Time, err error) {
	ts, err := s.snapshots(ctx)
	if err != nil {
		return cut, err
	}
	week := func(t time.Time) string { y, w := t.UTC().ISOWeek(); return fmt.Sprint(y, "-", w) }
	seen, kept := map[string]bool{}, ts[:0:0]
	for _, t := range ts {
		if seen[week(t)] && now.Sub(t) > time.Duration(keep.DailySnapshots)*24*time.Hour {
			if err := s.dropSnapshot(ctx, t); err != nil {
				return cut, err
			}
			continue
		}
		seen[week(t)] = true
		kept = append(kept, t)
	}
	// History can only begin at a snapshot, so it goes from one to the next.
	// The newest two always stay.
	for keep.MaxBytes > 0 && len(kept) > 2 {
		c, err := s.Coverage(ctx)
		if err != nil || c.Bytes <= keep.MaxBytes {
			return cut, err
		}
		if err := s.dropSnapshot(ctx, kept[0]); err != nil {
			return cut, err
		}
		cut, kept = kept[1], kept[1:]
		if err := s.dropBefore(ctx, cut); err != nil {
			return cut, err
		}
	}
	return cut, nil
}

// dropSnapshot forgets a snapshot before deleting it, so that no reader picks
// one that is half gone.
func (s *Store) dropSnapshot(ctx context.Context, t time.Time) error {
	at := t.UTC().Format("2006-01-02 15:04:05.000000")
	if err := s.conn.Exec(ctx, "ALTER TABLE keyframes DELETE WHERE ts = toDateTime64('"+at+"', 6, 'UTC') SETTINGS mutations_sync = 1"); err != nil {
		return fmt.Errorf("drop snapshot: %w", err)
	}
	if err := s.dropPartition(ctx, "route_snapshots", "(1, '"+t.UTC().Format(time.DateOnly)+"')"); err != nil {
		return fmt.Errorf("drop snapshot: %w", err)
	}
	return nil
}

// dropPartition drops one of any size. ClickHouse refuses more than 50 GB when
// it is not told that this is meant.
func (s *Store) dropPartition(ctx context.Context, table, which string) error {
	return s.conn.Exec(ctx, "ALTER TABLE "+table+" DROP PARTITION "+which+" SETTINGS max_partition_size_to_drop = 0") //nolint:wrapcheck // callers say what for
}

// dropBefore deletes the days of changes that end before a time.
func (s *Store) dropBefore(ctx context.Context, t time.Time) error {
	day := t.UTC().Format("20060102")
	parts, err := fetch[struct {
		Table string `ch:"table"`
		ID    string `ch:"partition_id"`
	}](ctx, s, `SELECT DISTINCT table, partition_id FROM system.parts WHERE active AND database = currentDatabase() AND (
		(table = 'route_events' AND partition_id < '`+day+`') OR
		(table = 'route_snapshots' AND partition_id LIKE '0-%' AND partition_id < '0-`+day+`'))`, newQuery())
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := s.dropPartition(ctx, p.Table, "ID '"+p.ID+"'"); err != nil {
			return fmt.Errorf("drop old changes: %w", err)
		}
	}
	return nil
}
