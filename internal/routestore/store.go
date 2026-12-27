// Package routestore keeps live routes and their history in ClickHouse.
package routestore

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

//go:embed schema/*.sql schema/columns.inc
var schemaFS embed.FS

// ErrQueryTooExpensive reports that a query hit its time or memory limit.
var ErrQueryTooExpensive = errors.New("query is too broad to finish in time; add a filter")

const (
	codeTimeout     = 159
	codeMemoryLimit = 241
	codeTooSlow     = 160
	codeBadRegexp   = 427
)

// ErrUnavailable means that the database could not be asked.
var ErrUnavailable = errors.New("ClickHouse is unavailable")

// ErrDSN will not go away by trying again.
var ErrDSN = errors.New("invalid ClickHouse DSN")

// ErrBadPattern reports an AS path expression ClickHouse cannot compile.
var ErrBadPattern = errors.New("AS path expression is not a valid regular expression")

// Store is a ClickHouse-backed route store. It is safe for concurrent use.
type Store struct {
	conn    driver.Conn
	explain func(context.Context) func(community string) string
}

// Explain makes the store say what the communities of the routes that it returns
// mean. f is called for each query. Followers, such as alerts, get no meanings: they
// may run where nobody knows them.
func (s *Store) Explain(f func(context.Context) func(community string) string) { s.explain = f }

// Open connects to ClickHouse using a DSN.
func Open(ctx context.Context, dsn string) (*Store, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, ErrDSN // The DSN holds a password.
	}
	if opts.Settings == nil {
		opts.Settings = clickhouse.Settings{}
	}
	opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	opts.MaxOpenConns, opts.MaxIdleConns = 32, 16
	opts.ReadTimeout = 5 * time.Minute
	opts.DialTimeout = 5 * time.Second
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

// Migrate brings the tables up to date and applies the retention periods. Only
// one process may do it at a time.
func (s *Store) Migrate(ctx context.Context, keep Retention) error {
	if keep.Days < 1 || keep.StatsDays < 1 || keep.DailySnapshots < 1 {
		return errors.New("retention must be at least one day")
	}
	if err := s.apply(ctx, schemaFS); err != nil {
		return err
	}
	// The state on the first day of the period needs the snapshot before it,
	// which can be a week older.
	history := keep.Days + 8
	for _, t := range []struct {
		table, col string
		days       int
	}{
		{"route_events", "intDiv(seq, 1000000000)", history}, {"route_snapshots", "taken", history}, {"keyframes", "ts", history},
		{"churn_1m", "minute", keep.StatsDays}, {"rib_counts", "ts", keep.StatsDays}, {"router_drops_1m", "minute", keep.StatsDays}, {"monitor_values", "ts", keep.StatsDays}, {"outside_updates", "ts", cmp.Or(keep.PublicDays, keep.Days, 90)}, {"prefix_origins", "last_seen", keep.StatsDays},
	} {
		if err := s.conn.Exec(ctx, fmt.Sprintf("ALTER TABLE %s MODIFY TTL toDateTime(%s) + INTERVAL %d DAY", t.table, t.col, t.days)); err != nil {
			return fmt.Errorf("set retention on %s: %w", t.table, err)
		}
	}
	return nil
}

// apply runs each schema file once. ClickHouse has no transactions, so a file
// that failed halfway runs again from its start: every statement must be one
// that can be repeated, such as CREATE TABLE IF NOT EXISTS.
func (s *Store) apply(ctx context.Context, from fs.FS) error {
	if err := s.conn.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (name String, applied_at DateTime DEFAULT now()) ENGINE = MergeTree ORDER BY name"); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}
	var done []string
	if err := s.conn.QueryRow(ctx, "SELECT groupArray(name) FROM schema_migrations").Scan(&done); err != nil {
		return fmt.Errorf("read applied migrations: %w", err)
	}
	columns, err := fs.ReadFile(from, "schema/columns.inc")
	if err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	files, err := fs.Glob(from, "schema/*.sql")
	if err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	sort.Strings(files)
	for _, f := range files {
		if slices.Contains(done, f) {
			continue
		}
		b, err := fs.ReadFile(from, f)
		if err != nil {
			return fmt.Errorf("read schema: %w", err)
		}
		for _, stmt := range statements(strings.ReplaceAll(string(b), "{{columns}}", strings.TrimSpace(string(columns)))) {
			if err := s.conn.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("apply %s: %w", f, err)
			}
		}
		if err := s.conn.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ({name:String})", clickhouse.Named("name", f)); err != nil {
			return fmt.Errorf("record %s: %w", f, err)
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
	// limited callers get a smaller share of the database.
	limited bool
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

// settings bound what one request may cost the shared database.
func (q *query) settings() clickhouse.Settings {
	s := clickhouse.Settings{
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
	if q.limited {
		s["max_execution_time"], s["max_threads"], s["max_memory_usage"] = 10, 2, uint64(1<<30)
		s["max_bytes_before_external_group_by"], s["max_bytes_before_external_sort"] = uint64(512<<20), uint64(512<<20)
	}
	return s
}

func (s *Store) selectInto(ctx context.Context, dest any, sql string, q *query) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(unhurried(ctx, q.settings())))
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
	} else if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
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
