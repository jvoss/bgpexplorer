package metastore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ASRange is what the operator calls an AS, or a range of them.
type ASRange struct {
	ID          int64     `db:"id" json:"id"`
	First       int64     `db:"first" json:"first"`
	Last        int64     `db:"last" json:"last"`
	Name        string    `db:"name" json:"name"`
	Description string    `db:"description" json:"description"`
	Ours        bool      `db:"ours" json:"ours" doc:"One of your own networks"`
	UpdatedAt   time.Time `db:"updated_at" json:"updated_at"`
}

// ASName is the name of one AS. The operator's own goes before the public one.
type ASName struct {
	ASN         int64  `db:"asn" json:"asn"`
	Name        string `db:"name" json:"name"`
	Description string `db:"description" json:"description,omitempty"`
	Public      string `db:"public" json:"public,omitempty" doc:"The public name, when an own one replaces it"`
	Source      string `db:"source" json:"source" enum:"own,public,reserved,none"`
	Ours        bool   `db:"ours" json:"-"`
}

const (
	rangeColumns = "id, first, last, name, description, ours, updated_at"
	ownName      = "LEFT JOIN LATERAL (SELECT name, description, ours FROM as_names WHERE a.asn BETWEEN first AND last ORDER BY last - first LIMIT 1) o ON true"
)

// ASNames looks up names. Every number gets an answer, if only an empty one.
func (s *Store) ASNames(ctx context.Context, asns []int64) ([]ASName, error) {
	return collect[ASName](ctx, s, `SELECT a.asn, coalesce(o.name, p.name, '') AS name, coalesce(o.description, '') AS description,
		CASE WHEN o.name IS NULL THEN '' ELSE coalesce(p.name, '') END AS public,
		CASE WHEN o.name IS NOT NULL THEN 'own' WHEN p.name IS NOT NULL THEN 'public' ELSE 'none' END AS source, coalesce(o.ours, false) AS ours
		FROM (SELECT DISTINCT unnest($1::bigint[]) AS asn) a `+ownName+` LEFT JOIN public_as_names p ON p.asn = a.asn ORDER BY a.asn`, asns)
}

// FindASNames searches names, the operator's own first. Ranges are left out,
// because no single number stands for them.
func (s *Store) FindASNames(ctx context.Context, text string, limit int) ([]ASName, error) {
	t := escapeLike.Replace(text)
	return collect[ASName](ctx, s, `SELECT asn, name, description, '' AS public, source, false AS ours FROM (
		  SELECT first AS asn, name, description, 'own' AS source FROM as_names WHERE first = last AND (name ILIKE $1 OR description ILIKE $1)
		  UNION ALL SELECT asn, name, '', 'public' FROM public_as_names p WHERE name ILIKE $1
		    AND NOT EXISTS (SELECT 1 FROM as_names WHERE p.asn BETWEEN first AND last)) x
		ORDER BY source, name ILIKE $2 DESC, length(name), asn LIMIT $3`, "%"+t+"%", t+"%", limit)
}

// FindOpenASNames is FindASNames for people who may not know what the operator
// calls others. Those are found by their public name.
func (s *Store) FindOpenASNames(ctx context.Context, text string, limit int) ([]ASName, error) {
	t := escapeLike.Replace(text)
	return collect[ASName](ctx, s, `SELECT asn, name, '' AS description, '' AS public, source, false AS ours FROM (
		  SELECT first AS asn, name, 'own' AS source FROM as_names WHERE first = last AND ours AND name ILIKE $1
		  UNION ALL SELECT asn, name, 'public' FROM public_as_names p WHERE name ILIKE $1
		    AND NOT EXISTS (SELECT 1 FROM as_names WHERE ours AND p.asn BETWEEN first AND last)) x
		ORDER BY source, name ILIKE $2 DESC, length(name), asn LIMIT $3`, "%"+t+"%", t+"%", limit)
}

// ASRanges lists the operator's own names.
func (s *Store) ASRanges(ctx context.Context) ([]ASRange, error) {
	return collect[ASRange](ctx, s, "SELECT "+rangeColumns+" FROM as_names ORDER BY first, last")
}

// SaveASRanges stores names, all or nothing. One without an ID replaces the
// same range when replace is set.
func (s *Store) SaveASRanges(ctx context.Context, rs []ASRange, replace bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for i := range rs {
			r := &rs[i]
			sql, args := "INSERT INTO as_names (first, last, name, description, ours) VALUES ($1, $2, $3, $4, $5)", []any{r.First, r.Last, r.Name, r.Description, r.Ours}
			switch {
			case r.ID != 0:
				sql, args = "UPDATE as_names SET first = $1, last = $2, name = $3, description = $4, ours = $5, updated_at = now() WHERE id = $6", append(args, r.ID)
			case replace:
				sql += " ON CONFLICT (first, last) DO UPDATE SET name = excluded.name, description = excluded.description, ours = excluded.ours, updated_at = now()"
			}
			tag, err := tx.Exec(ctx, sql, args...)
			if err != nil {
				return wrap("save AS name", err)
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}
		return nil
	})
}

// DeleteASRange removes one of the operator's own names.
func (s *Store) DeleteASRange(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM as_names WHERE id = $1", id)
}

// LoadPublicASNames replaces the public list.
func (s *Store) LoadPublicASNames(ctx context.Context, names map[uint32]string) error {
	rows := make([][]any, 0, len(names))
	for asn, name := range names {
		rows = append(rows, []any{int64(asn), name})
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Readers go on seeing the old list. Only another load has to wait.
		if _, err := tx.Exec(ctx, "LOCK TABLE public_as_names IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return wrap("lock AS names", err)
		}
		if _, err := tx.Exec(ctx, "CREATE TEMP TABLE fresh (asn bigint PRIMARY KEY, name text NOT NULL) ON COMMIT DROP"); err != nil {
			return wrap("prepare AS names", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"fresh"}, []string{"asn", "name"}, pgx.CopyFromRows(rows)); err != nil {
			return wrap("copy AS names", err)
		}
		// Few names change from day to day, so few rows are written.
		for _, sql := range []string{
			"DELETE FROM public_as_names p WHERE NOT EXISTS (SELECT 1 FROM fresh f WHERE f.asn = p.asn)",
			"INSERT INTO public_as_names SELECT asn, name FROM fresh ON CONFLICT (asn) DO UPDATE SET name = excluded.name WHERE public_as_names.name != excluded.name",
			"INSERT INTO public_as_names_load (loaded_at) VALUES (now()) ON CONFLICT (one) DO UPDATE SET loaded_at = now()",
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return wrap("store AS names", err)
			}
		}
		return nil
	})
}

// PublicASNames says how many public names are stored, and since when.
func (s *Store) PublicASNames(ctx context.Context) (count int, loaded *time.Time, err error) {
	err = s.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM public_as_names), (SELECT loaded_at FROM public_as_names_load)").Scan(&count, &loaded)
	return count, loaded, wrap("count AS names", err)
}

// OwnNetworks returns the AS numbers of the operator: those marked as such, or
// else those that the peered routers use.
func (s *Store) OwnNetworks(ctx context.Context) ([]ASRange, error) {
	return collect[ASRange](ctx, s, `WITH marked AS (SELECT `+rangeColumns+` FROM as_names WHERE ours)
		SELECT * FROM marked
		UNION ALL SELECT DISTINCT 0::bigint, local_asn, local_asn, '', '', true, now() FROM peers
		WHERE local_asn != 0 AND NOT EXISTS (SELECT 1 FROM marked) ORDER BY 2`)
}
