// Package metastore keeps everything that is not a route in PostgreSQL: users,
// keys, the VRF catalog, collector and peer state, anomalies and the audit log.
package metastore

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Errors callers can act on.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("already exists")
	ErrInUse    = errors.New("still in use")
	// ErrUnavailable means that the database could not be asked.
	ErrUnavailable = errors.New("PostgreSQL is unavailable")
	// ErrDSN will not go away by trying again.
	ErrDSN = errors.New("invalid PostgreSQL DSN")
)

// Advisory lock keys.
const (
	lockMigrate int64 = 0x62677078_0001
	lockSchema  int64 = 0x62677078_0004
	lockLeader  int64 = 0x62677078_0002
)

// Store is a PostgreSQL-backed metadata store. It is safe for concurrent use.
type Store struct {
	pool *pgxpool.Pool

	accessMu    sync.Mutex
	access      []AccessRule
	accessUntil time.Time
}

// Open connects using a DSN.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, ErrDSN // The DSN holds a password.
	}
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "30000"
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("reach PostgreSQL: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases connections.
func (s *Store) Close() { s.pool.Close() }

// Ping checks the connection.
func (s *Store) Ping(ctx context.Context) error { return wrap("ping", s.pool.Ping(ctx)) }

// Migrate applies pending migrations. Concurrent callers take turns.
func (s *Store) Migrate(ctx context.Context) error {
	files, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return fmt.Errorf("list migrations: %w", err)
	}
	sort.Strings(files)
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockMigrate); err != nil {
			return wrap("lock migrations", err)
		}
		if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return wrap("create migration table", err)
		}
		for _, f := range files {
			tag, err := tx.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ($1) ON CONFLICT DO NOTHING", f)
			if err != nil {
				return wrap("record migration", err)
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			sql, err := migrationFS.ReadFile(f)
			if err != nil {
				return fmt.Errorf("read migration: %w", err)
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return wrap("apply "+f, err)
			}
		}
		return nil
	})
}

// Alone runs f while no other process does, waiting for its turn. ClickHouse has
// no locks, so the changes of its schema take one from here.
func (s *Store) Alone(ctx context.Context, f func() error) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockSchema); err != nil {
			return wrap("lock schema", err)
		}
		return f()
	})
}

// Lead runs f while this process holds the leader lock, so that singleton
// jobs run in one replica. It waits for the lock and returns when f does, when
// the lock's connection dies, or when the context ends.
func (s *Store) Lead(ctx context.Context, f func(ctx context.Context)) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return wrap("acquire connection", err)
	}
	defer conn.Release()
	for {
		var ok bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockLeader).Scan(&ok); err != nil {
			return wrap("try leader lock", err)
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(5 * time.Second):
		}
	}
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); f(lctx) }()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			_, err := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", lockLeader)
			return wrap("release leader lock", err)
		case <-t.C:
			pctx, stop := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			stop()
			if err != nil && ctx.Err() == nil {
				cancel() // The lock died with the connection; someone else may lead.
				<-done
				return wrap("keep leader lock", err)
			}
		}
	}
}

func (s *Store) tx(ctx context.Context, f func(pgx.Tx) error) error {
	return wrap("transaction", pgx.BeginFunc(ctx, s.pool, f))
}

func wrap(what string, err error) error {
	if err == nil {
		return nil
	}
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrConflict), errors.Is(err, ErrInUse):
		return err
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pe) && pe.Code == "23505":
		return ErrConflict
	case errors.As(err, &pe) && pe.Code == "23503":
		return ErrNotFound
	case unreachable(err):
		return fmt.Errorf("%w: %s: %w", ErrUnavailable, what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func unreachable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnavailable) {
		return false
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) { // Shutting down, or out of connections.
		return strings.HasPrefix(pe.Code, "57P") || pe.Code == "53300"
	}
	var ce *pgconn.ConnectError
	var ne net.Error
	return errors.As(err, &ce) || errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || pgconn.SafeToRetry(err)
}

func collect[T any](ctx context.Context, s *Store, sql string, args ...any) ([]T, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, wrap("query", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[T])
	if err != nil {
		return nil, wrap("query", err)
	}
	return out, nil // CollectRows returns an empty slice, never nil.
}

func one[T any](ctx context.Context, s *Store, sql string, args ...any) (T, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, wrap("query", err)
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[T])
	return v, wrap("query", err)
}

// exec runs a statement that must touch a row.
func (s *Store) exec(ctx context.Context, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err != nil {
		return wrap("execute", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
