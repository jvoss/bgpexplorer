package metastore

import (
	"context"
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
