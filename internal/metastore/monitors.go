package metastore

import (
	"context"
	"net/netip"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// MonitorConfig is what a monitor looks at and when it speaks up. Which fields
// apply depends on its kind.
type MonitorConfig struct {
	Query string `json:"query,omitempty" maxLength:"1000" doc:"Routes to look at, in search terms. Empty means all, for thresholds only"`

	Metric       string   `json:"metric,omitempty" enum:"routes,destinations,routers,origins,as_paths,next_hops,path_length,updates" doc:"threshold: what to measure. updates are per minute"`
	Per          string   `json:"per,omitempty" enum:"all,router,peer,rd" doc:"threshold: measure all together, or each router, peer or route distinguisher on its own"`
	Below        *float64 `json:"below,omitempty" doc:"threshold: raise when lower than this"`
	Above        *float64 `json:"above,omitempty" doc:"threshold: raise when higher than this"`
	DropsPercent float64  `json:"drops_percent,omitempty" minimum:"0" maximum:"100" doc:"threshold: raise when lower by this much than at the start of the window"`
	RisesPercent float64  `json:"rises_percent,omitempty" minimum:"0" maximum:"100000" doc:"threshold: raise when higher by this much than at the start of the window"`
	Window       int      `json:"window_minutes,omitempty" minimum:"0" maximum:"10080" doc:"threshold: how far to look back for drops and rises"`
	For          int      `json:"for_minutes,omitempty" minimum:"0" maximum:"1440" doc:"threshold: how long it has to last"`

	Attributes []string `json:"attributes,omitempty" maxItems:"12" doc:"change: as_path, origin_as, next_hop, local_pref, med, origin, communities, route_targets, labels, or presence for routes that come and go"`
	MinRouters int      `json:"min_routers,omitempty" minimum:"0" maximum:"100000" doc:"change: stay quiet when fewer routers see it"`

	Must string `json:"must,omitempty" maxLength:"1000" doc:"expect: search terms that every route has to match"`

	Prefixes         []netip.Prefix `json:"prefixes,omitempty" maxItems:"20" doc:"public: prefixes to look up in outside sources"`
	Networks         []uint32       `json:"networks,omitempty" maxItems:"5" doc:"public: AS numbers to follow: every prefix that they announce, or with prefixes only those inside them. A new one is a finding"`
	Origins          []uint32       `json:"origins,omitempty" maxItems:"20" doc:"public: AS numbers that may announce them"`
	Upstreams        []uint32       `json:"upstreams,omitempty" maxItems:"100" doc:"public: neighbors that may carry them to the internet. Empty means any"`
	MinVantagePoints int            `json:"min_vantage_points,omitempty" minimum:"0" maximum:"1000" doc:"public: stay quiet while fewer vantage points see something wrong"`
	MinVisibility    float64        `json:"min_visibility,omitempty" minimum:"0" maximum:"100" doc:"public: percentage of outside vantage points that have to see them"`
}

// Monitor is a condition that somebody wants to know about.
type Monitor struct {
	ID        int64         `db:"id" json:"id"`
	Name      string        `db:"name" json:"name"`
	Enabled   bool          `db:"enabled" json:"enabled"`
	Kind      string        `db:"kind" json:"kind" enum:"threshold,change,expect,public"`
	Severity  string        `db:"severity" json:"severity" enum:"info,warning,critical"`
	Config    MonitorConfig `db:"config" json:"config"`
	UpdatedBy string        `db:"updated_by" json:"updated_by"`
	UpdatedAt time.Time     `db:"updated_at" json:"updated_at"`
	LastRun   *time.Time    `db:"last_run" json:"last_run,omitempty"`
	LastError string        `db:"last_error" json:"last_error,omitempty"`
	Open      int64         `db:"open" json:"open" doc:"Anomalies it has open now"`
}

const (
	monitorColumns = "id, name, enabled, kind, severity, config, updated_by, updated_at"
	// Anomalies carry the monitor in their fingerprint.
	monitorPrefix = "'monitor|' || m.id || '|%'"
)

// MonitorFingerprint starts the fingerprints of what a monitor finds.
func MonitorFingerprint(id int64) string { return "monitor|" + strconv.FormatInt(id, 10) + "|" }

const selectMonitors = `SELECT ` + monitorColumns + `, last_run, coalesce(last_error, '') AS last_error,
	(SELECT count(*) FROM anomalies a WHERE a.kind = 'monitor' AND a.status != 'resolved' AND a.fingerprint LIKE ` + monitorPrefix + `) AS open
	FROM (SELECT * FROM monitors LEFT JOIN monitor_runs USING (id)) m `

// Monitors lists all monitors by name.
func (s *Store) Monitors(ctx context.Context) ([]Monitor, error) {
	return collect[Monitor](ctx, s, selectMonitors+"ORDER BY name")
}

// Monitor returns one monitor.
func (s *Store) Monitor(ctx context.Context, id int64) (Monitor, error) {
	return one[Monitor](ctx, s, selectMonitors+"WHERE id = $1", id)
}

// SaveMonitor adds a monitor, or replaces the one with its ID. What an earlier
// version found is closed.
func (s *Store) SaveMonitor(ctx context.Context, m *Monitor) (Monitor, error) {
	id := m.ID
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if id == 0 {
			return wrap("add monitor", tx.QueryRow(ctx, `INSERT INTO monitors (name, enabled, kind, severity, config, updated_by) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
				m.Name, m.Enabled, m.Kind, m.Severity, m.Config, m.UpdatedBy).Scan(&id))
		}
		// What it looks at now is no news, so it starts afresh.
		if _, err := tx.Exec(ctx, `DELETE FROM monitor_networks n USING monitors m WHERE n.id = $1 AND m.id = $1
			AND (NOT n.asn = ANY($2::bigint[]) OR m.config->'prefixes' IS DISTINCT FROM $3::jsonb->'prefixes')`, id, nonNil(m.Config.Networks), m.Config); err != nil {
			return wrap("forget networks", err)
		}
		tag, err := tx.Exec(ctx, `UPDATE monitors SET name = $2, enabled = $3, kind = $4, severity = $5, config = $6, updated_by = $7, updated_at = now() WHERE id = $1`,
			id, m.Name, m.Enabled, m.Kind, m.Severity, m.Config, m.UpdatedBy)
		if err != nil {
			return wrap("change monitor", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return closeMonitor(ctx, tx, id, m.UpdatedBy)
	})
	if err != nil {
		return Monitor{}, err
	}
	return s.Monitor(ctx, id)
}

// NetworkPrefixes are the prefixes known of a network, and since when. The time
// is zero for those that were there when the monitor started.
type NetworkPrefixes map[netip.Prefix]time.Time

// MonitorNetworks returns what a monitor knows of the networks it follows. A
// network that it has not looked at yet is missing.
func (s *Store) MonitorNetworks(ctx context.Context, id int64) (map[uint32]NetworkPrefixes, error) {
	type row struct {
		ASN      int64           `db:"asn"`
		Prefixes NetworkPrefixes `db:"prefixes"`
	}
	rows, err := collect[row](ctx, s, "SELECT asn, prefixes FROM monitor_networks WHERE id = $1", id)
	out := make(map[uint32]NetworkPrefixes, len(rows))
	for _, r := range rows {
		out[uint32(r.ASN)] = r.Prefixes //nolint:gosec // written from the same type
	}
	return out, err
}

// LearnPrefixes adds prefixes to what a monitor knows of a network. What it knew
// before keeps its time.
func (s *Store) LearnPrefixes(ctx context.Context, id int64, asn uint32, ps NetworkPrefixes) error {
	if ps == nil {
		ps = NetworkPrefixes{}
	}
	// The monitor may have been deleted just now.
	_, err := s.pool.Exec(ctx, `INSERT INTO monitor_networks (id, asn, prefixes) SELECT id, $2, $3 FROM monitors WHERE id = $1
		ON CONFLICT (id, asn) DO UPDATE SET prefixes = excluded.prefixes || monitor_networks.prefixes`, id, asn, ps)
	return wrap("learn prefixes", err)
}

// ForgetPrefixes removes prefixes that a network has given up.
func (s *Store) ForgetPrefixes(ctx context.Context, id int64, asn uint32, ps []netip.Prefix) error {
	text := make([]string, len(ps))
	for i, p := range ps {
		text[i] = p.String()
	}
	_, err := s.pool.Exec(ctx, "UPDATE monitor_networks SET prefixes = prefixes - $3::text[] WHERE id = $1 AND asn = $2", id, asn, text)
	return wrap("forget prefixes", err)
}

func closeMonitor(ctx context.Context, tx pgx.Tx, id int64, by string) error {
	_, err := tx.Exec(ctx, "UPDATE anomalies SET status = 'resolved', updated_by = $2 WHERE kind = 'monitor' AND status != 'resolved' AND fingerprint LIKE 'monitor|' || $1::bigint || '|%'", id, by)
	return wrap("close anomalies", err)
}

// DeleteMonitor removes a monitor and closes what it found.
func (s *Store) DeleteMonitor(ctx context.Context, id int64, by string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM monitors WHERE id = $1", id)
		if err != nil {
			return wrap("delete monitor", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return closeMonitor(ctx, tx, id, by)
	})
}

// MonitorRan records a run, and closes findings that are over: those not in
// holding for a condition, or those older than quiet for an event.
func (s *Store) MonitorRan(ctx context.Context, m *Monitor, problem string, holding []string, quiet time.Duration) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// The row disappears with the monitor, which may have happened just now.
		if _, err := tx.Exec(ctx, `INSERT INTO monitor_runs (id, last_run, last_error) SELECT id, now(), $2 FROM monitors WHERE id = $1
			ON CONFLICT (id) DO UPDATE SET last_run = now(), last_error = excluded.last_error`, m.ID, problem); err != nil {
			return wrap("record monitor run", err)
		}
		if problem != "" {
			return nil // Nobody knows whether it is over.
		}
		_, err := tx.Exec(ctx, `UPDATE anomalies SET status = 'resolved', updated_by = 'system' WHERE kind = 'monitor' AND status != 'resolved'
			AND fingerprint LIKE 'monitor|' || $1::bigint || '|%' AND NOT fingerprint = ANY($2) AND ($3::interval = '0'::interval OR last_seen <= now() - $3::interval)`, m.ID, nonNil(holding), quiet)
		return wrap("close anomalies", err)
	})
}

func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

// LookupPolicy says what may be asked of sources outside.
type LookupPolicy struct {
	AllowPrivate bool           `db:"allow_private" json:"allow_private" doc:"Also ask about private and reserved addresses and AS numbers"`
	Ranges       []netip.Prefix `db:"ranges" json:"ranges" maxItems:"500" doc:"Ask only about addresses in these ranges. Empty means any"`
	Enabled      []string       `db:"enabled" json:"enabled" maxItems:"50" doc:"Sources that may be asked. All others are off"`
	UpdatedBy    string         `db:"updated_by" json:"updated_by,omitempty" readOnly:"true"`
	UpdatedAt    *time.Time     `db:"updated_at" json:"updated_at,omitempty" readOnly:"true"`
}

// LookupPolicy returns the policy. Without one, nothing may be asked.
func (s *Store) LookupPolicy(ctx context.Context) (LookupPolicy, error) {
	ps, err := collect[LookupPolicy](ctx, s, "SELECT allow_private, ranges, enabled, updated_by, updated_at FROM lookup_policy")
	if err != nil || len(ps) == 0 {
		return LookupPolicy{Ranges: []netip.Prefix{}, Enabled: []string{}}, err
	}
	return ps[0], nil
}

// SetLookupPolicy replaces the policy.
func (s *Store) SetLookupPolicy(ctx context.Context, p *LookupPolicy, by string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO lookup_policy (allow_private, ranges, enabled, updated_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (one) DO UPDATE SET allow_private = excluded.allow_private, ranges = excluded.ranges, enabled = excluded.enabled,
		updated_by = excluded.updated_by, updated_at = now()`, p.AllowPrivate, nonNil(p.Ranges), nonNil(p.Enabled), by)
	return wrap("set lookup policy", err)
}
