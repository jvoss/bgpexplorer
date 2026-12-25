// Package routestore keeps live routes and their history in ClickHouse.
package routestore

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

//go:embed schema/*.sql
var schemaFS embed.FS

// ErrQueryTooExpensive reports that a query hit its time or memory limit.
var ErrQueryTooExpensive = errors.New("query is too broad to finish in time; add a filter")

const (
	codeTimeout     = 159
	codeMemoryLimit = 241
	codeTooSlow     = 160
	codeBadRegexp   = 427
)

// ErrBadPattern reports an AS path expression ClickHouse cannot compile.
var ErrBadPattern = errors.New("AS path expression is not a valid regular expression")

// Store is a ClickHouse-backed route store. It is safe for concurrent use.
type Store struct {
	conn driver.Conn
}

// Open connects to ClickHouse using a DSN.
func Open(ctx context.Context, dsn string) (*Store, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, errors.New("invalid ClickHouse DSN") // The DSN holds a password.
	}
	if opts.Settings == nil {
		opts.Settings = clickhouse.Settings{}
	}
	opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	opts.MaxOpenConns, opts.MaxIdleConns = 32, 16
	opts.ReadTimeout = 5 * time.Minute
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("open ClickHouse: %w", err)
	}
	if err := conn.Ping(ctx); err != nil {
		return nil, fmt.Errorf("reach ClickHouse: %w", err)
	}
	return &Store{conn: conn}, nil
}

// Close releases connections.
func (s *Store) Close() error {
	if err := s.conn.Close(); err != nil {
		return fmt.Errorf("close ClickHouse: %w", err)
	}
	return nil
}

// Ping checks the connection.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.conn.Ping(ctx); err != nil {
		return fmt.Errorf("ping ClickHouse: %w", err)
	}
	return nil
}

// Migrate creates missing tables and applies the retention period.
func (s *Store) Migrate(ctx context.Context, retentionDays int) error {
	if retentionDays < 1 {
		return errors.New("retention must be at least one day")
	}
	files, err := schemaFS.ReadDir("schema")
	if err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
	for _, f := range files {
		b, err := schemaFS.ReadFile("schema/" + f.Name())
		if err != nil {
			return fmt.Errorf("read schema: %w", err)
		}
		for _, stmt := range statements(string(b)) {
			if err := s.conn.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("apply %s: %w", f.Name(), err)
			}
		}
	}
	for table, col := range map[string]string{"route_events": "ts", "churn_1m": "minute", "rib_counts": "ts", "keyframes": "ts"} {
		q := fmt.Sprintf("ALTER TABLE %s MODIFY TTL toDateTime(%s) + INTERVAL %d DAY", table, col, retentionDays)
		if err := s.conn.Exec(ctx, q); err != nil {
			return fmt.Errorf("set retention on %s: %w", table, err)
		}
	}
	return nil
}

func statements(sql string) []string {
	var lines []string
	for l := range strings.Lines(sql) {
		if !strings.HasPrefix(strings.TrimSpace(l), "--") {
			lines = append(lines, l)
		}
	}
	var out []string
	for st := range strings.SplitSeq(strings.Join(lines, ""), ";") {
		if st = strings.TrimSpace(st); st != "" {
			out = append(out, st)
		}
	}
	return out
}

// query is a statement under construction. Values never enter the SQL text;
// they travel as typed server-side parameters.
type query struct {
	params clickhouse.Parameters
	rep    *strings.Replacer
}

func newQuery() *query {
	return &query{
		params: clickhouse.Parameters{},
		// The server reads parameters in its escaped text format.
		rep: strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`),
	}
}

// arg binds a value and returns its placeholder.
func (q *query) arg(chType string, v any) string {
	name := fmt.Sprintf("p%d", len(q.params))
	var text string
	switch x := v.(type) {
	case string:
		text = q.rep.Replace(x)
	case time.Time:
		text = x.UTC().Format("2006-01-02 15:04:05.000000")
	default:
		text = fmt.Sprint(x)
	}
	q.params[name] = text
	return "{" + name + ":" + chType + "}"
}

func (q *query) str(v string) string     { return q.arg("String", v) }
func (q *query) u32(v uint32) string     { return q.arg("UInt32", v) }
func (q *query) u64(v uint64) string     { return q.arg("UInt64", v) }
func (q *query) time(v time.Time) string { return q.arg("DateTime64(6,'UTC')", v) }

func (q *query) list(vs []string) string {
	ph := make([]string, len(vs))
	for i, v := range vs {
		ph[i] = q.str(v)
	}
	return strings.Join(ph, ", ")
}

// readSettings bound what one request may cost the shared database.
func readSettings() clickhouse.Settings {
	return clickhouse.Settings{
		"max_execution_time":                          30,
		"max_memory_usage":                            uint64(4 << 30),
		"use_skip_indexes_if_final":                   1,
		"use_skip_indexes_if_final_exact_mode":        1,
		"do_not_merge_across_partitions_select_final": 1,
		"max_bytes_before_external_group_by":          uint64(2 << 30),
		"max_bytes_before_external_sort":              uint64(2 << 30),
		"allow_experimental_correlated_subqueries":    0,
		"max_threads":                                 8,
	}
}

func (s *Store) selectInto(ctx context.Context, dest any, sql string, q *query) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(readSettings()))
	return classify(s.conn.Select(ctx, dest, sql))
}

func classify(err error) error {
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		switch ex.Code {
		case codeTimeout, codeMemoryLimit, codeTooSlow:
			return ErrQueryTooExpensive
		case codeBadRegexp:
			return ErrBadPattern
		}
	}
	if err != nil {
		return fmt.Errorf("query ClickHouse: %w", err)
	}
	return nil
}

func fetch[T any](ctx context.Context, s *Store, sql string, q *query) ([]T, error) {
	var out []T
	if err := s.selectInto(ctx, &out, sql, q); err != nil {
		return nil, err
	}
	return nonNil(out), nil
}
