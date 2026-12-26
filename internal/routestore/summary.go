package routestore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

type backgroundKey struct{}

// Background marks work that nobody waits for. Its queries may take minutes,
// and use few threads, so that people who look something up go first.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, 4)
}

func unhurried(ctx context.Context, s clickhouse.Settings) clickhouse.Settings {
	if threads, ok := ctx.Value(backgroundKey{}).(int); ok {
		s["max_execution_time"], s["max_threads"] = 240, threads
	}
	return s
}

// SaveSummary stores an answer that took a read of the whole live table.
func (s *Store) SaveSummary(ctx context.Context, name string, at time.Time, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO summaries (name, at, body)")
	if err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	defer func() { _ = batch.Abort() }()
	if err := batch.Append(name, at, string(body)); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	return nil
}

// Summary reads the newest answer of a name into v, and says when it was made.
// The time is zero when there is none.
func (s *Store) Summary(ctx context.Context, name string, v any) (time.Time, error) {
	q := newQuery()
	rows, err := fetch[struct {
		At   time.Time `ch:"at"`
		Body string    `ch:"body"`
	}](ctx, s, "SELECT at, body FROM summaries WHERE name = "+q.str(name)+" ORDER BY at DESC LIMIT 1", q)
	if err != nil || len(rows) == 0 {
		return time.Time{}, err
	}
	if err := json.Unmarshal([]byte(rows[0].Body), v); err != nil {
		return time.Time{}, fmt.Errorf("read summary %s: %w", name, err)
	}
	return rows[0].At, nil
}
