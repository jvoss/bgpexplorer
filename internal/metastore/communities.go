package metastore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jvoss/bgpexplorer/internal/communities"
)

// CommunityName is what the operator says a community means.
type CommunityName struct {
	ID        int64     `db:"id" json:"id"`
	Pattern   string    `db:"pattern" json:"pattern"`
	Text      string    `db:"text" json:"text"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

// Communities lists what the operator explained.
func (s *Store) Communities(ctx context.Context) ([]CommunityName, error) {
	return collect[CommunityName](ctx, s, "SELECT id, pattern, text, updated_at FROM communities ORDER BY pattern")
}

// SaveCommunities stores explanations, all or nothing. One without an ID
// replaces the same pattern when replace is set.
func (s *Store) SaveCommunities(ctx context.Context, cs []CommunityName, replace bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for i := range cs {
			c := &cs[i]
			sql, args := "INSERT INTO communities (pattern, text) VALUES ($1, $2)", []any{c.Pattern, c.Text}
			switch {
			case c.ID != 0:
				sql, args = "UPDATE communities SET pattern = $1, text = $2, updated_at = now() WHERE id = $3", append(args, c.ID)
			case replace:
				sql += " ON CONFLICT (pattern) DO UPDATE SET text = excluded.text, updated_at = now()"
			}
			tag, err := tx.Exec(ctx, sql, args...)
			if err != nil {
				return wrap("save community", err)
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}
		return nil
	})
}

// DeleteCommunity removes one of the operator's own explanations.
func (s *Store) DeleteCommunity(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM communities WHERE id = $1", id)
}

// LoadPublicCommunities replaces the public list.
func (s *Store) LoadPublicCommunities(ctx context.Context, es []communities.Entry) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE public_communities IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return wrap("lock communities", err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM public_communities"); err != nil {
			return wrap("replace communities", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"public_communities"}, []string{"pattern", "text"},
			pgx.CopyFromSlice(len(es), func(i int) ([]any, error) { return []any{es[i].Pattern, es[i].Text}, nil })); err != nil {
			return wrap("copy communities", err)
		}
		_, err := tx.Exec(ctx, "INSERT INTO public_communities_load (loaded_at) VALUES (now()) ON CONFLICT (one) DO UPDATE SET loaded_at = now()")
		return wrap("store communities", err)
	})
}

// PublicCommunities returns the public list, and since when it is there.
func (s *Store) PublicCommunities(ctx context.Context) (es []communities.Entry, loaded *time.Time, err error) {
	// The time first: a list that is newer than its time is only read once more.
	if err := s.pool.QueryRow(ctx, "SELECT max(loaded_at) FROM public_communities_load").Scan(&loaded); err != nil {
		return nil, nil, wrap("read communities", err)
	}
	es, err = collect[communities.Entry](ctx, s, "SELECT pattern, text FROM public_communities")
	return es, loaded, err
}
