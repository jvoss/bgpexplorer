package routestore

import (
	"context"
	"encoding/json"
	"errors"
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

// Summary is an answer that took a read of the whole live table.
type Summary struct {
	Name  string
	At    time.Time
	Value any
}

// SaveSummaries stores answers with one insert: each insert makes files, however
// little is in it. One that cannot be written does not keep the others out.
func (s *Store) SaveSummaries(ctx context.Context, all ...Summary) error {
	if len(all) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO summaries (name, at, body)")
	if err != nil {
		return fmt.Errorf("write summaries: %w", err)
	}
	defer func() { _ = batch.Abort() }()
	var errs []error
	for _, one := range all {
		body, err := json.Marshal(one.Value)
		if err != nil {
			errs = append(errs, fmt.Errorf("write summary %s: %w", one.Name, err))
			continue
		}
		if err := batch.Append(one.Name, one.At, string(body)); err != nil {
			return fmt.Errorf("write summary %s: %w", one.Name, err)
		}
	}
	if batch.Rows() > 0 {
		if err := batch.Send(); err != nil {
			errs = append(errs, fmt.Errorf("write summaries: %w", err))
		}
	}
	return errors.Join(errs...)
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
