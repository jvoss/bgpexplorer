package metastore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Maintenance is planned work, during which alerts wait.
type Maintenance struct {
	ID        int64     `db:"id" json:"id"`
	Name      string    `db:"name" json:"name"`
	StartsAt  time.Time `db:"starts_at" json:"starts_at"`
	EndsAt    time.Time `db:"ends_at" json:"ends_at"`
	Routers   []string  `db:"routers" json:"routers"`
	Locations []string  `db:"locations" json:"locations"`
	CreatedBy string    `db:"created_by" json:"created_by"`
	Reference *string   `db:"reference" json:"reference,omitempty" doc:"What another system calls it"`
}

const maintenanceColumns = "id, name, starts_at, ends_at, routers, locations, created_by, reference"

// Maintenance lists planned work that has not been over for longer than the
// given time, the next first.
func (s *Store) Maintenance(ctx context.Context, past time.Duration) ([]Maintenance, error) {
	return collect[Maintenance](ctx, s, "SELECT "+maintenanceColumns+" FROM maintenance WHERE ends_at > now() - $1::interval ORDER BY starts_at, id", past)
}

// SaveMaintenance adds planned work, or replaces the one with its ID or reference.
func (s *Store) SaveMaintenance(ctx context.Context, m *Maintenance) (Maintenance, error) {
	if m.ID == 0 {
		return one[Maintenance](ctx, s, `INSERT INTO maintenance (name, starts_at, ends_at, routers, locations, created_by, reference) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (reference) DO UPDATE SET name = excluded.name, starts_at = excluded.starts_at, ends_at = excluded.ends_at, routers = excluded.routers, locations = excluded.locations
			RETURNING `+maintenanceColumns,
			m.Name, m.StartsAt, m.EndsAt, m.Routers, m.Locations, m.CreatedBy, m.Reference)
	}
	return one[Maintenance](ctx, s, "UPDATE maintenance SET name = $1, starts_at = $2, ends_at = $3, routers = $4, locations = $5, reference = coalesce($6, reference) WHERE id = $7 RETURNING "+maintenanceColumns,
		m.Name, m.StartsAt, m.EndsAt, m.Routers, m.Locations, m.Reference, m.ID)
}

// DeleteMaintenance removes planned work. What waited for its end is sent soon.
func (s *Store) DeleteMaintenance(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM maintenance WHERE id = $1", id)
}

// DeleteMaintenanceFor removes the planned work of another system.
func (s *Store) DeleteMaintenanceFor(ctx context.Context, reference string) error {
	return s.exec(ctx, "DELETE FROM maintenance WHERE reference = $1", reference)
}

// HoldAlerts remembers anomalies that a rule keeps to itself for now.
func (s *Store) HoldAlerts(ctx context.Context, rule int64, anomalies []int64) error {
	if len(anomalies) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, "INSERT INTO held_alerts SELECT $1, unnest($2::bigint[]) ON CONFLICT DO NOTHING", rule, anomalies)
	return wrap("hold alerts", err)
}

// ReleaseAlerts forgets held anomalies, and says which of them were held.
func (s *Store) ReleaseAlerts(ctx context.Context, rule int64, anomalies []int64) ([]int64, error) {
	if len(anomalies) == 0 {
		return nil, nil
	}
	type row struct {
		ID int64 `db:"anomaly_id"`
	}
	rows, err := collect[row](ctx, s, "DELETE FROM held_alerts WHERE rule_id = $1 AND anomaly_id = ANY($2) RETURNING anomaly_id", rule, anomalies)
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out, err
}

// HeldAlerts returns the anomalies that a rule holds and that are still open.
func (s *Store) HeldAlerts(ctx context.Context, rule int64, limit int) ([]Anomaly, error) {
	return collect[Anomaly](ctx, s, "SELECT "+anomalyColumns+" FROM anomalies WHERE status = 'open' AND id IN (SELECT anomaly_id FROM held_alerts WHERE rule_id = $1) ORDER BY id LIMIT $2", rule, limit)
}

// HeldSessions returns the sessions whose end a rule kept quiet about, as they
// are now. Time is when they went down.
func (s *Store) HeldSessions(ctx context.Context, rule int64) ([]PeerEvent, error) {
	return collect[PeerEvent](ctx, s, `SELECT 0::bigint AS id, h.ts, h.collector, h.peer_id, p.router_name, p.address, p.asn, p.source, p.rib,
		  (p.up OR p.since > h.ts) AS up, p.down_reason AS reason
		FROM held_sessions h JOIN peers p ON p.collector = h.collector AND p.id = h.peer_id WHERE h.rule_id = $1 ORDER BY h.ts`, rule)
}

// HoldSessions remembers sessions that went down.
func (s *Store) HoldSessions(ctx context.Context, rule int64, es []PeerEvent) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for i := range es {
			if _, err := tx.Exec(ctx, `INSERT INTO held_sessions VALUES ($1, $2, $3, $4)
				ON CONFLICT (rule_id, collector, peer_id) DO UPDATE SET ts = excluded.ts`, rule, es[i].Collector, es[i].PeerID, es[i].Time); err != nil {
				return wrap("hold sessions", err)
			}
		}
		return nil
	})
}

// ReleaseSessions forgets held sessions.
func (s *Store) ReleaseSessions(ctx context.Context, rule int64, es []PeerEvent) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for i := range es {
			if _, err := tx.Exec(ctx, "DELETE FROM held_sessions WHERE rule_id = $1 AND collector = $2 AND peer_id = $3", rule, es[i].Collector, es[i].PeerID); err != nil {
				return wrap("release sessions", err)
			}
		}
		return nil
	})
}
