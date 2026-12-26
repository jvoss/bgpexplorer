package metastore

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// VRF is a catalog entry: a named set of route targets.
type VRF struct {
	ID          int64     `db:"id" json:"id"`
	Name        string    `db:"name" json:"name"`
	Description string    `db:"description" json:"description"`
	Customer    string    `db:"customer" json:"customer"`
	Import      []string  `db:"import" json:"import_targets" doc:"A route with any of these targets is in the VRF"`
	Export      []string  `db:"export" json:"export_targets" doc:"Targets the VRF attaches to its own routes"`
	CreatedAt   time.Time `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time `db:"updated_at" json:"updated_at"`
}

const vrfSelect = `SELECT v.id, v.name, v.description, v.customer, v.created_at, v.updated_at,
	coalesce(array_agg(t.rt ORDER BY t.rt) FILTER (WHERE t.direction = 'import'), '{}') AS import,
	coalesce(array_agg(t.rt ORDER BY t.rt) FILTER (WHERE t.direction = 'export'), '{}') AS export
	FROM vrfs v LEFT JOIN vrf_targets t ON t.vrf_id = v.id`

// VRFs lists the catalog.
func (s *Store) VRFs(ctx context.Context) ([]VRF, error) {
	return collect[VRF](ctx, s, vrfSelect+" GROUP BY v.id ORDER BY v.name")
}

// VRF returns one entry.
func (s *Store) VRF(ctx context.Context, id int64) (VRF, error) {
	return one[VRF](ctx, s, vrfSelect+" WHERE v.id = $1 GROUP BY v.id", id)
}

// VRFByName finds an entry whatever the case of its name.
func (s *Store) VRFByName(ctx context.Context, name string) (VRF, error) {
	return one[VRF](ctx, s, vrfSelect+" WHERE lower(v.name) = lower($1) GROUP BY v.id ORDER BY v.name = $1 DESC, v.id LIMIT 1", name)
}

// FindVRFs returns entries whose name, customer, description or one of whose
// route targets contains a text, in name order after a given name.
func (s *Store) FindVRFs(ctx context.Context, text, after string, limit int) ([]VRF, error) {
	return collect[VRF](ctx, s, vrfSelect+` WHERE v.id IN (SELECT v.id FROM vrfs v WHERE v.name > $2 AND ($1 = '' OR v.name ILIKE $3 OR v.customer ILIKE $3
		  OR v.description ILIKE $3 OR v.id IN (SELECT vrf_id FROM vrf_targets WHERE rt LIKE $3)) ORDER BY v.name LIMIT $4)
		GROUP BY v.id ORDER BY v.name`, text, after, "%"+escapeLike.Replace(text)+"%", limit)
}

var escapeLike = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// CountVRFs returns the number of entries FindVRFs would list in all.
func (s *Store) CountVRFs(ctx context.Context, text string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM vrfs v WHERE $1 = '' OR v.name ILIKE $2 OR v.customer ILIKE $2
		OR v.description ILIKE $2 OR v.id IN (SELECT vrf_id FROM vrf_targets WHERE rt LIKE $2)`, text, "%"+escapeLike.Replace(text)+"%").Scan(&n)
	return n, wrap("count VRFs", err)
}

// VRFsWithTargets returns the entries that import or export any of the targets.
func (s *Store) VRFsWithTargets(ctx context.Context, rts []string) ([]VRF, error) {
	if len(rts) == 0 {
		return []VRF{}, nil
	}
	return collect[VRF](ctx, s, vrfSelect+" WHERE v.id IN (SELECT vrf_id FROM vrf_targets WHERE rt = ANY($1)) GROUP BY v.id ORDER BY v.name", rts)
}

// Importer is a VRF that imports a route, and one target that makes it do so.
type Importer struct {
	ID                     int64
	Name, Customer, Target string
}

// Importers are the first VRFs by name that import a route, and how many do.
type Importers struct {
	VRFs  []Importer
	Count int
}

// Importers finds the VRFs that import each set of route targets. among limits
// the answer to some VRFs; nil means all of them, and empty means none.
//
// All routes of a page can carry one target that thousands of VRFs import. So
// the database lists the VRFs of each target once, and sets are joined here.
func (s *Store) Importers(ctx context.Context, sets [][]string, among []int64, limit int) ([]Importers, error) {
	out, rts := make([]Importers, len(sets)), slices.Concat(sets...)
	slices.Sort(rts)
	if rts = slices.Compact(rts); len(rts) == 0 || (among != nil && len(among) == 0) {
		return out, nil
	}
	type row struct {
		RT  string  `db:"rt"`
		IDs []int64 `db:"ids"`
		// Places are where these VRFs stand among all of the answer, by name.
		Places []int32 `db:"places"`
	}
	rows, err := collect[row](ctx, s, `WITH hit AS (
			SELECT t.rt, v.id, dense_rank() OVER (ORDER BY v.name) - 1 AS place
			FROM vrf_targets t JOIN vrfs v ON v.id = t.vrf_id
			WHERE t.rt = ANY($1) AND t.direction = 'import' AND ($2::bigint[] IS NULL OR v.id = ANY($2)))
		SELECT rt, array_agg(id ORDER BY place) AS ids, array_agg(place::int ORDER BY place) AS places FROM hit GROUP BY rt`, rts, among)
	if err != nil {
		return nil, err
	}
	of, last := map[string]*row{}, int32(-1)
	for i := range rows {
		of[rows[i].RT], last = &rows[i], max(last, rows[i].Places[len(rows[i].Places)-1])
	}
	type hit struct {
		place int32
		Importer
	}
	seen, first := make([]int, last+1), make([][]hit, len(sets)) // seen holds the last set, plus one, that had the VRF.
	ids := []int64{}
	for i, set := range sets {
		for _, t := range slices.Sorted(slices.Values(set)) {
			r := of[t]
			if r == nil {
				continue
			}
			for k, p := range r.Places {
				if seen[p] == i+1 {
					continue
				}
				seen[p] = i + 1
				if out[i].Count++; k < limit { // The first of all are among the first of each.
					first[i] = append(first[i], hit{p, Importer{ID: r.IDs[k], Target: t}})
				}
			}
		}
		slices.SortFunc(first[i], func(a, b hit) int { return cmp.Compare(a.place, b.place) })
		first[i] = first[i][:min(limit, len(first[i]))]
		for _, h := range first[i] {
			ids = append(ids, h.ID)
		}
	}
	type named struct {
		ID       int64  `db:"id"`
		Name     string `db:"name"`
		Customer string `db:"customer"`
	}
	ns, err := collect[named](ctx, s, "SELECT id, name, customer FROM vrfs WHERE id = ANY($1)", ids)
	if err != nil {
		return nil, err
	}
	known := make(map[int64]named, len(ns))
	for _, n := range ns {
		known[n.ID] = n
	}
	for i := range first {
		for _, h := range first[i] {
			if n, ok := known[h.ID]; ok { // Somebody may have deleted it just now.
				out[i].VRFs = append(out[i].VRFs, Importer{n.ID, n.Name, n.Customer, h.Target})
			}
		}
	}
	return out, nil
}

// VRFsByID returns the entries with these IDs. Deleted ones are missing.
func (s *Store) VRFsByID(ctx context.Context, ids []int64) ([]VRF, error) {
	return collect[VRF](ctx, s, vrfSelect+" WHERE v.id = ANY($1) GROUP BY v.id ORDER BY v.name", ids)
}

// KnownTargets returns every route target in the catalog.
func (s *Store) KnownTargets(ctx context.Context) (map[string]bool, error) {
	type row struct {
		RT string `db:"rt"`
	}
	rows, err := collect[row](ctx, s, "SELECT DISTINCT rt FROM vrf_targets")
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.RT] = true
	}
	return out, err
}

// SaveVRF creates an entry when its ID is zero, and replaces it otherwise.
func (s *Store) SaveVRF(ctx context.Context, v *VRF) (VRF, error) {
	id := v.ID
	err := s.tx(ctx, func(tx pgx.Tx) error {
		sql := "INSERT INTO vrfs (name, description, customer) VALUES ($1, $2, $3) RETURNING id"
		args := []any{v.Name, v.Description, v.Customer}
		if id != 0 {
			sql = "UPDATE vrfs SET name = $1, description = $2, customer = $3, updated_at = now() WHERE id = $4 RETURNING id"
			args = append(args, id)
		}
		if err := tx.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			return wrap("save VRF", err)
		}
		return replaceTargets(ctx, tx, []int64{id}, []VRF{*v})
	})
	if err != nil {
		return VRF{}, err
	}
	return s.VRF(ctx, id)
}

func replaceTargets(ctx context.Context, tx pgx.Tx, ids []int64, vrfs []VRF) error {
	if _, err := tx.Exec(ctx, "DELETE FROM vrf_targets WHERE vrf_id = ANY($1)", ids); err != nil {
		return wrap("clear targets", err)
	}
	var vid []int64
	var rt, dir []string
	for i, id := range ids {
		v := &vrfs[i]
		for _, t := range v.Import {
			vid, rt, dir = append(vid, id), append(rt, t), append(dir, "import")
		}
		for _, t := range v.Export {
			vid, rt, dir = append(vid, id), append(rt, t), append(dir, "export")
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO vrf_targets (vrf_id, rt, direction)
		SELECT * FROM unnest($1::bigint[], $2::text[], $3::text[]) ON CONFLICT DO NOTHING`, vid, rt, dir)
	return wrap("save targets", err)
}

// ImportVRFs creates or replaces entries by name, all or nothing.
func (s *Store) ImportVRFs(ctx context.Context, vrfs []VRF) error {
	names, descs, custs := make([]string, len(vrfs)), make([]string, len(vrfs)), make([]string, len(vrfs))
	for i := range vrfs {
		names[i], descs[i], custs[i] = vrfs[i].Name, vrfs[i].Description, vrfs[i].Customer
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `INSERT INTO vrfs (name, description, customer)
			SELECT * FROM unnest($1::text[], $2::text[], $3::text[])
			ON CONFLICT (name) DO UPDATE SET description = excluded.description, customer = excluded.customer, updated_at = now()
			RETURNING name, id`, names, descs, custs)
		if err != nil {
			return wrap("import VRFs", err)
		}
		byName := map[string]int64{}
		var name string
		var id int64
		if _, err := pgx.ForEachRow(rows, []any{&name, &id}, func() error { byName[name] = id; return nil }); err != nil {
			return wrap("import VRFs", err)
		}
		ids := make([]int64, len(vrfs))
		for i, n := range names {
			ids[i] = byName[n]
		}
		return replaceTargets(ctx, tx, ids, vrfs)
	})
}

// DeleteVRF removes an entry.
func (s *Store) DeleteVRF(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM vrfs WHERE id = $1", id)
}
