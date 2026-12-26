package metastore

import (
	"context"
	"net/netip"
	"time"
)

// What detectors look at.
const (
	ScopeAll  = "all"  // Every route.
	ScopeMine = "mine" // What the operator announces, or named as theirs.
)

// AnomalyScope is what the detectors look at, unless a kind says otherwise.
type AnomalyScope struct {
	Scope     string         `db:"scope" json:"scope" enum:"all,mine"`
	Prefixes  []netip.Prefix `db:"prefixes" json:"prefixes" doc:"Prefixes and ranges of yours, besides those that your AS numbers announce"`
	UpdatedBy string         `db:"updated_by" json:"updated_by,omitempty"`
	UpdatedAt *time.Time     `db:"updated_at" json:"updated_at,omitempty"`
}

// AnomalyScope returns the setting. Until somebody touches it, that is everything.
func (s *Store) AnomalyScope(ctx context.Context) (AnomalyScope, error) {
	as, err := collect[AnomalyScope](ctx, s, "SELECT scope, prefixes, updated_by, updated_at FROM anomaly_scope")
	if err != nil || len(as) == 0 {
		return AnomalyScope{Scope: ScopeAll, Prefixes: []netip.Prefix{}}, err
	}
	return as[0], nil
}

// SetAnomalyScope replaces the setting.
func (s *Store) SetAnomalyScope(ctx context.Context, scope string, prefixes []netip.Prefix, by string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO anomaly_scope (scope, prefixes, updated_by) VALUES ($1, $2, $3)
		ON CONFLICT (one) DO UPDATE SET scope = excluded.scope, prefixes = excluded.prefixes, updated_by = excluded.updated_by, updated_at = now()`,
		scope, nonNil(prefixes), by)
	return wrap("set anomaly scope", err)
}

// LimitAnomalyKind sets what one kind looks at. Empty means what all do.
func (s *Store) LimitAnomalyKind(ctx context.Context, kind, scope, by string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO anomaly_kinds (kind, enabled, scope, updated_by) VALUES ($1, true, $2, $3)
		ON CONFLICT (kind) DO UPDATE SET scope = excluded.scope, updated_by = excluded.updated_by, updated_at = now()`, kind, scope, by)
	return wrap("limit anomaly kind", err)
}

// AnomaliesOf returns those of the given kinds that are not over.
func (s *Store) AnomaliesOf(ctx context.Context, kinds []string) ([]Anomaly, error) {
	return collect[Anomaly](ctx, s, "SELECT "+anomalyColumns+" FROM anomalies WHERE status != 'resolved' AND kind = ANY($1)", kinds)
}

// CloseAnomalies resolves these.
func (s *Store) CloseAnomalies(ctx context.Context, ids []int64, by string) error {
	_, err := s.pool.Exec(ctx, "UPDATE anomalies SET status = 'resolved', updated_by = $2 WHERE id = ANY($1) AND status != 'resolved'", ids, by)
	return wrap("close anomalies", err)
}
