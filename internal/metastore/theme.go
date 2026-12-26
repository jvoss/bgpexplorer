package metastore

import (
	"context"
	"encoding/json"
	"time"
)

// Theme holds the colors that an administrator chose for the site.
type Theme struct {
	Colors    json.RawMessage `db:"colors"` // Nil means the default.
	UpdatedBy string          `db:"updated_by"`
	UpdatedAt time.Time       `db:"updated_at"`
}

// Theme returns the colors of the site.
func (s *Store) Theme(ctx context.Context) (Theme, error) {
	ts, err := collect[Theme](ctx, s, "SELECT colors, updated_by, updated_at FROM theme")
	if err != nil || len(ts) == 0 {
		return Theme{}, err
	}
	return ts[0], nil
}

// SetTheme replaces the colors. Nil goes back to the default.
func (s *Store) SetTheme(ctx context.Context, colors json.RawMessage, by string) error {
	if colors == nil {
		_, err := s.pool.Exec(ctx, "DELETE FROM theme")
		return wrap("reset theme", err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO theme (colors, updated_by) VALUES ($1, $2)
		ON CONFLICT (one) DO UPDATE SET colors = excluded.colors, updated_by = excluded.updated_by, updated_at = now()`, colors, by)
	return wrap("set theme", err)
}
