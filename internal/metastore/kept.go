package metastore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// The routes of a session that ended are kept while its collector waits for the
// router. The collector then says whether the next session goes on with them.

// kept is true for peers that are down and whose routes are kept.
const kept = "(NOT up AND held_since IS NOT NULL AND table_session = session_id)"

// PeerKept records the end of a session whose routes stay for now.
func (s *Store) PeerKept(ctx context.Context, p *Peer, at time.Time, reason string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE peers SET up = false, since = $4, flaps = flaps + 1, down_reason = $5, synced = true, held_since = $4,
			  table_id = CASE WHEN table_session = session_id THEN table_id ELSE session_id END, table_session = session_id
			WHERE collector = $1 AND id = $2 AND session_id = $3 AND up`, p.Collector, p.ID, p.SessionID, at, reason); err != nil {
			return wrap("record peer down", err)
		}
		return peerEvent(ctx, tx, p, false, at, reason)
	})
}

// TableLost records that the routes of a session are not kept any longer.
// Whoever calls it queues a sweep first.
func (s *Store) TableLost(ctx context.Context, p *Peer) error {
	// The sweep sets the time once more when it is done.
	_, err := s.pool.Exec(ctx, "UPDATE peers SET held_since = NULL, withdrawn_at = now(), leftover = false WHERE collector = $1 AND id = $2 AND session_id = $3 AND "+kept, p.Collector, p.ID, p.SessionID)
	return wrap("record lost table", err)
}

// MissingRoutes are routes of a kept table that the router did not announce
// again, by the fingerprints that the collector has of them.
type MissingRoutes struct {
	ID        int64
	Collector string
	PeerID    string
	Seq       int64
	Keys      []uint64
	Covered   bool // As in Sweep.
}

// QueueMissing remembers routes to withdraw, as of a time.
func (s *Store) QueueMissing(ctx context.Context, collector, peer string, seq int64, keys []uint64) error {
	signed := make([]int64, len(keys)) // PostgreSQL has no other numbers.
	for i, k := range keys {
		signed[i] = int64(k) //nolint:gosec // the same bits
	}
	_, err := s.pool.Exec(ctx, "INSERT INTO missing_routes (collector, peer_id, seq, keys) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING", collector, peer, seq, signed)
	return wrap("queue missing routes", err)
}

// Missing returns the oldest of them: at most so many lists, and no more after
// they have that many routes together.
func (s *Store) Missing(ctx context.Context, lists, routes int) ([]MissingRoutes, error) {
	rows, err := collect[struct {
		ID        int64   `db:"id"`
		Collector string  `db:"collector"`
		PeerID    string  `db:"peer_id"`
		Seq       int64   `db:"seq"`
		Keys      []int64 `db:"keys"`
		Covered   bool    `db:"covered"`
	}](ctx, s, `WITH m AS (SELECT id, collector, peer_id, seq, keys FROM (
			SELECT *, sum(size) OVER (ORDER BY id) - size AS before FROM (SELECT * FROM missing_routes ORDER BY id LIMIT $1) AS f
		  ) AS f WHERE before < $2), v AS (`+covering("m")+`)
		SELECT m.*, coalesce(v.covered, false) AS covered FROM m LEFT JOIN v ON v.collector = m.collector AND v.id = m.peer_id ORDER BY m.id`, lists, routes)
	out := make([]MissingRoutes, len(rows))
	for i := range rows {
		r := &rows[i]
		out[i] = MissingRoutes{ID: r.ID, Collector: r.Collector, PeerID: r.PeerID, Seq: r.Seq, Keys: make([]uint64, len(r.Keys)), Covered: r.Covered}
		for j, k := range r.Keys {
			out[i].Keys[j] = uint64(k) //nolint:gosec // the same bits
		}
	}
	return out, err
}

// MissingDone forgets what was withdrawn.
func (s *Store) MissingDone(ctx context.Context, ms []MissingRoutes) error {
	ids := make([]int64, len(ms))
	for i := range ms {
		ids[i] = ms[i].ID
	}
	_, err := s.pool.Exec(ctx, "DELETE FROM missing_routes WHERE id = ANY($1)", ids)
	return wrap("finish missing routes", err)
}

// covering tells for the peers in a table of the statement whether another
// collector sees the same view, so that the router still has those routes.
func covering(of string) string {
	return `SELECT collector, id, speaker != collector OR (NOT up AND live_copies > 0) AS covered FROM peer_views
		WHERE view IN (SELECT p.view FROM peers p JOIN ` + of + ` ON p.collector = ` + of + `.collector AND p.id = ` + of + `.peer_id)`
}

// Unchecked returns peers whose present session goes on with an earlier table,
// and whose table nobody has counted since. It leaves out those of which routes
// are still being withdrawn.
func (s *Store) Unchecked(ctx context.Context, limit int) ([]Peer, error) {
	// Collectors say every 30 seconds how large their tables are.
	return collect[Peer](ctx, s, "SELECT "+peerColumns+` FROM peer_views p WHERE up AND synced AND since < now() - interval '1 minute'
		AND current_table != session_id AND checked_session IS DISTINCT FROM session_id
		AND NOT EXISTS (SELECT 1 FROM missing_routes m WHERE m.collector = p.collector AND m.peer_id = p.id)
		AND NOT EXISTS (SELECT 1 FROM sweeps w WHERE w.collector = p.collector AND w.peer_id = p.id) ORDER BY since LIMIT $1`, limit)
}

// TableChecked notes that the table of a session was counted, and with renew
// that the next session must not go on with it.
func (s *Store) TableChecked(ctx context.Context, p *Peer, renew bool) error {
	_, err := s.pool.Exec(ctx, "UPDATE peers SET checked_session = session_id, renew = renew OR $4 WHERE collector = $1 AND id = $2 AND session_id = $3",
		p.Collector, p.ID, p.SessionID, renew)
	return wrap("record check of a table", err)
}

// Renewal is a table that must not go on in another session.
type Renewal struct {
	PeerID  string `db:"id"`
	TableID int64  `db:"table_id"`
}

// Renewals lists those of a collector.
func (s *Store) Renewals(ctx context.Context, collector string) ([]Renewal, error) {
	return collect[Renewal](ctx, s, "SELECT id, table_id FROM peers WHERE collector = $1 AND renew AND table_session = session_id ORDER BY id", collector)
}

// Kept is a session that is down while its routes stay.
type Kept struct {
	Copy
	Since time.Time `db:"since"`
}

// KeptAt lists them, now or at a time in the past. Of the past it also names
// sessions whose routes went at once.
func (s *Store) KeptAt(ctx context.Context, at time.Time) ([]Kept, error) {
	if at.IsZero() {
		return collect[Kept](ctx, s, "SELECT collector, id, held_since AS since FROM peers WHERE held_since IS NOT NULL AND "+kept)
	}
	// Routes are kept for an hour at most.
	return collect[Kept](ctx, s, `SELECT collector, peer_id AS id, ts AS since FROM (
		SELECT DISTINCT ON (collector, peer_id) collector, peer_id, ts, up FROM peer_events
		WHERE ts <= $1 AND ts > $1 - interval '2 hours' ORDER BY collector, peer_id, ts DESC) e WHERE NOT up`, at)
}
