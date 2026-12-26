package metastore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// A collector whose access is withdrawn, or that is removed, loses all of its
// routes. Nobody vouches for them any more, and it may not have behaved: it may
// have sent routes of routers that it never announced, or with a wrong time. So
// a job goes by its name only.
//
// It starts once the connection has ended, because until then more may arrive,
// and it repeats once for what was still on its way. Until the first pass is
// done, a collector of that name has to wait. After it, the collector has to
// start anew: what it sent before is gone, and only a fresh start sends whole
// tables again.

// Errors for a collector whose routes were withdrawn.
var (
	ErrPurging = errors.New("the routes that it had are still being withdrawn")
	ErrStale   = errors.New("it has not started anew since its routes were withdrawn")
)

// settled is after how long nothing of an ended connection can arrive any more,
// even if its end was never recorded.
const settled = "3 minutes"

// Purge asks to withdraw all routes of a collector.
type Purge struct {
	Collector string    `db:"collector"`
	Covered   []string  `db:"covered"` // Peers that another collector sees as well.
	Asked     time.Time `db:"asked"`
	Last      bool      `db:"last"`
}

// purge ends all sessions of a collector and asks for the withdrawal.
func purge(ctx context.Context, tx pgx.Tx, id, reason string) error {
	for _, x := range []struct {
		what, sql string
		args      []any
	}{
		{"queue withdrawal", `INSERT INTO collector_purges (collector, covered, stream)
			SELECT id, coalesce((SELECT array_agg(p.id) FROM peer_views p WHERE p.collector = c.id AND (p.speaker != p.collector OR p.live_copies > p.live::int)), '{}'),
			  CASE WHEN connected THEN stream ELSE '' END FROM collectors c WHERE id = $1
			ON CONFLICT (collector) DO UPDATE SET covered = excluded.covered, stream = excluded.stream, asked = clock_timestamp(), passes = 0, running = false`, []any{id}},
		{"record peer events", "INSERT INTO peer_events (ts, collector, peer_id, up, reason) SELECT now(), collector, id, false, $2 FROM peers WHERE collector = $1 AND up ON CONFLICT DO NOTHING", []any{id, reason}},
		{"end sessions", "UPDATE peers SET up = false, since = now(), down_reason = $2, synced = true, leftover = false WHERE collector = $1 AND (up OR NOT synced)", []any{id, reason}},
		{"forget sweeps", "DELETE FROM sweeps WHERE collector = $1", []any{id}},
	} {
		if _, err := tx.Exec(ctx, x.sql, x.args...); err != nil {
			return wrap(x.what, err)
		}
	}
	return nil
}

// admit decides whether a collector may go on after its routes were withdrawn.
func admit(ctx context.Context, tx pgx.Tx, id string, boot int64) error {
	var busy bool
	var asked time.Time
	err := tx.QueryRow(ctx, "SELECT passes = 0 OR running, asked FROM collector_purges WHERE collector = $1 FOR UPDATE", id).Scan(&busy, &asked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return wrap("look for withdrawals", err)
	case boot <= asked.UnixNano():
		return ErrStale
	case busy:
		return ErrPurging
	}
	_, err = tx.Exec(ctx, "DELETE FROM collector_purges WHERE collector = $1", id)
	return wrap("forget withdrawal", err)
}

// StartPurges returns the withdrawals that are due. Their collectors cannot
// connect until PurgeDone.
func (s *Store) StartPurges(ctx context.Context) ([]Purge, error) {
	return collect[Purge](ctx, s, `UPDATE collector_purges SET running = true, stream = ''
		WHERE running OR (passes = 0 AND stream = '') OR (passes < 2 AND asked < now() - interval '`+settled+`')
		RETURNING collector, covered, asked, asked < now() - interval '`+settled+`' AS last`)
}

// PurgeDone records a withdrawal, unless somebody asked for another meanwhile.
func (s *Store) PurgeDone(ctx context.Context, p *Purge) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE collector_purges SET running = false, passes = CASE WHEN $3 THEN 2 ELSE 1 END WHERE collector = $1 AND asked = $2 AND running", p.Collector, p.Asked, p.Last)
		if err != nil || tag.RowsAffected() == 0 {
			return wrap("record withdrawal", err)
		}
		// A session may have been reported while the connection ended.
		_, err = tx.Exec(ctx, "UPDATE peers SET up = false, synced = true, leftover = false WHERE collector = $1 AND up", p.Collector)
		return wrap("end sessions", err)
	})
}

// RevokeCollector withdraws a collector's access, whatever it identifies itself
// with, and its routes. It can be repeated.
func (s *Store) RevokeCollector(ctx context.Context, id string) error {
	if err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := lockCollector(ctx, tx, id); err != nil {
			return err
		}
		if err := purge(ctx, tx, id, "the collector's access was revoked"); err != nil {
			return err
		}
		if err := revokePass(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE collectors SET revoked_at = coalesce(revoked_at, now()), connected = false WHERE id = $1", id)
		return wrap("revoke collector", err)
	}); err != nil {
		return err
	}
	return s.Elect(ctx)
}

// RestoreCollector gives it back to the key or certificate that it had. A pass for
// the name stays revoked.
func (s *Store) RestoreCollector(ctx context.Context, id string) error {
	return s.exec(ctx, "UPDATE collectors SET revoked_at = NULL WHERE id = $1 AND revoked_at IS NOT NULL", id)
}

// DeleteCollector forgets a retired collector, its key, its peers and their
// routes. If it still runs, it has to ask again, also with a pass.
func (s *Store) DeleteCollector(ctx context.Context, id string) error {
	if err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := lockCollector(ctx, tx, id); err != nil {
			return err
		}
		if err := purge(ctx, tx, id, "the collector was removed"); err != nil {
			return err
		}
		if err := revokePass(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM collectors WHERE id = $1", id)
		return wrap("delete collector", err)
	}); err != nil {
		return err
	}
	return s.Elect(ctx)
}

// revokePass makes sure that a collector which was cut off or removed does not
// come back by itself.
func revokePass(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "INSERT INTO collector_passes_revoked (collector) VALUES ($1) ON CONFLICT DO NOTHING", id)
	return wrap("revoke pass", err)
}

func lockCollector(ctx context.Context, tx pgx.Tx, id string) error {
	var found bool
	err := tx.QueryRow(ctx, "SELECT true FROM collectors WHERE id = $1 FOR UPDATE", id).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return wrap("find collector", err)
}
