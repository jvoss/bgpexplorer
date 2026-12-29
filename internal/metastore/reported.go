package metastore

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Table is the table of a VRF as a router reports it over BMP. The
// distinguisher means something only together with the router: where none is
// configured, FRRouting sends the number that the VRF happens to have there.
type Table struct {
	Router string `db:"router_name"`
	RD     string `db:"vrf_rd"`
}

// Label names a table for people as long as its router does not. A number that
// the router made up says nothing without the router.
func (t Table) Label() string {
	if strings.HasPrefix(t.RD, "0:") {
		return t.RD + " on " + t.Router
	}
	return t.RD
}

// reported lists the tables with their names. It says the same as Label. One is
// nameless if the router made its number up and may give it to another VRF.
const reported = `(SELECT router_name, vrf_rd, coalesce(nullif(max(vrf_name), ''),
	CASE WHEN vrf_rd LIKE '0:%' THEN vrf_rd || ' on ' || router_name ELSE vrf_rd END) AS name,
	max(vrf_name) = '' AND vrf_rd LIKE '0:%' AS nameless, bool_or(up) AS up
	FROM peers WHERE vrf_rd != '' GROUP BY router_name, vrf_rd) t`

// AnyTables reports whether some router reports a VRF.
func (s *Store) AnyTables(ctx context.Context) (bool, error) {
	var any bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM peers WHERE vrf_rd != '')").Scan(&any)
	return any, wrap("look for reported VRFs", err)
}

// TablesNamed returns the tables of a VRF on every router that reports it,
// whatever the case of its name.
func (s *Store) TablesNamed(ctx context.Context, name string) ([]Table, error) {
	return collect[Table](ctx, s, "SELECT router_name, vrf_rd FROM "+reported+" WHERE lower(name) = lower($1) ORDER BY router_name, vrf_rd", name)
}

// NamesOfTables says what these tables are called. Those that no router reports
// any more keep their label.
func (s *Store) NamesOfTables(ctx context.Context, tables []Table) (map[Table]string, error) {
	out := make(map[Table]string, len(tables))
	if len(tables) == 0 {
		return out, nil
	}
	routers, rds := make([]string, len(tables)), make([]string, len(tables))
	for i, t := range tables {
		routers[i], rds[i], out[t] = t.Router, t.RD, t.Label()
	}
	type row struct {
		Table
		Name string `db:"name"`
	}
	rows, err := collect[row](ctx, s, `SELECT router_name, vrf_rd, max(vrf_name) AS name FROM peers
		WHERE vrf_name != '' AND (router_name, vrf_rd) IN (SELECT * FROM unnest($1::text[], $2::text[])) GROUP BY router_name, vrf_rd`, routers, rds)
	for _, r := range rows {
		out[r.Table] = r.Name
	}
	return out, err
}

// ReportedVRF is a VRF and how many routers report it.
type ReportedVRF struct {
	Name    string `db:"name"`
	Routers int    `db:"routers"`
}

// FindTables returns reported VRFs whose name contains a text. Those that start
// with it come first.
func (s *Store) FindTables(ctx context.Context, text string, limit int) ([]ReportedVRF, error) {
	t := escapeLike.Replace(text)
	return collect[ReportedVRF](ctx, s, "SELECT name, count(DISTINCT router_name)::int AS routers FROM "+reported+`
		WHERE name ILIKE $1 GROUP BY name ORDER BY name ILIKE $2 DESC, name LIMIT $3`, "%"+t+"%", t+"%", limit)
}

// OpenVRF is a VRF that routers report, and whether guests may see it.
type OpenVRF struct {
	Name     string `db:"name" json:"name" doc:"What the routers call it. Without a name its distinguisher, with the router where only that knows the number"`
	Routers  int    `db:"routers" json:"routers" doc:"How many reported it, until it is removed"`
	Up       int    `db:"up" json:"up" doc:"How many of them report it now"`
	Guests   bool   `db:"guests" json:"guests" doc:"Whether guests may see it, when an access rule lets them in"`
	Nameless bool   `db:"nameless" json:"nameless" doc:"The router sends only a number that can mean another VRF later, so guests cannot get it"`
}

// ReportedVRFs lists the VRFs that routers report and whose name contains a
// text, by name, after the given one. Names that differ only in case are one.
func (s *Store) ReportedVRFs(ctx context.Context, text, after string, limit int) ([]OpenVRF, int, error) {
	const from = " FROM (SELECT lower(name) AS key, min(name) AS name, count(DISTINCT router_name)::int AS routers, bool_and(nameless) AS nameless, (count(DISTINCT router_name) FILTER (WHERE up))::int AS up FROM " + reported + " WHERE name ILIKE $1 GROUP BY 1) v"
	like := "%" + escapeLike.Replace(text) + "%"
	var total int
	if err := s.pool.QueryRow(ctx, "SELECT count(*)::int"+from, like).Scan(&total); err != nil {
		return nil, 0, wrap("count reported VRFs", err)
	}
	vs, err := collect[OpenVRF](ctx, s, "SELECT v.name, routers, up, nameless, EXISTS (SELECT 1 FROM public_vrfs p WHERE p.name = key) AS guests"+from+
		" WHERE $2 = '' OR key > lower($2) ORDER BY key LIMIT $3", like, after, limit)
	return vs, total, err
}

// OpenToGuests lets guests see a VRF that routers report, on each router that
// has one of this name, or closes it again. It returns ErrNotFound for one that
// no router reports by a lasting name.
func (s *Store) OpenToGuests(ctx context.Context, name string, open bool, by string) error {
	if !open {
		_, err := s.pool.Exec(ctx, "DELETE FROM public_vrfs WHERE name = lower($1)", name)
		return wrap("close VRF to guests", err)
	}
	return s.exec(ctx, `INSERT INTO public_vrfs (name, updated_by) SELECT lower($1), $2 WHERE EXISTS (SELECT 1 FROM `+reported+` WHERE lower(name) = lower($1) AND NOT nameless)
		ON CONFLICT (name) DO UPDATE SET updated_by = excluded.updated_by, updated_at = now()`, name, by)
}

// RemoveReported forgets a VRF on every router that does not report it any more,
// and returns how many sessions went with it. Like in RemovePeers, one whose
// routes are kept or still being withdrawn stays. When no router is left, it is closed to
// guests: another VRF may get the name later.
func (s *Store) RemoveReported(ctx context.Context, name, by string) (int, error) {
	var gone []Copy
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM peers p WHERE NOT up AND (router_name, vrf_rd) IN (SELECT router_name, vrf_rd FROM `+reported+` WHERE lower(name) = lower($1) AND NOT up) AND NOT `+kept+`
			AND NOT EXISTS (SELECT 1 FROM sweeps w WHERE w.collector = p.collector AND w.peer_id = p.id) RETURNING collector, id`, name)
		if err != nil {
			return wrap("remove VRF", err)
		}
		if gone, err = pgx.CollectRows(rows, pgx.RowToStructByName[Copy]); err != nil || len(gone) == 0 {
			return wrap("remove VRF", err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM public_vrfs WHERE name = lower($1) AND NOT EXISTS (SELECT 1 FROM "+reported+" WHERE lower(name) = lower($1))", name); err != nil {
			return wrap("close VRF to guests", err)
		}
		return closeRemoved(ctx, tx, gone, by)
	})
	return len(gone), err
}

// PublicTable is a table that guests may see, with its name.
type PublicTable struct {
	Table
	Name string `db:"name"`
}

// PublicTables returns the tables that guests may see.
func (s *Store) PublicTables(ctx context.Context) ([]PublicTable, error) {
	var any bool // Mostly there are none, and every request of a guest asks.
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM public_vrfs)").Scan(&any); err != nil || !any {
		return nil, wrap("look for public VRFs", err)
	}
	return collect[PublicTable](ctx, s, "SELECT router_name, vrf_rd, name FROM "+reported+" WHERE lower(name) IN (SELECT name FROM public_vrfs) AND NOT nameless ORDER BY lower(name), router_name, vrf_rd")
}
