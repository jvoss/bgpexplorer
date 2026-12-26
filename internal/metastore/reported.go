package metastore

import (
	"context"
	"strings"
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

// reported lists the tables with their names. It says the same as Label.
const reported = `(SELECT router_name, vrf_rd, coalesce(nullif(max(vrf_name), ''),
	CASE WHEN vrf_rd LIKE '0:%' THEN vrf_rd || ' on ' || router_name ELSE vrf_rd END) AS name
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
