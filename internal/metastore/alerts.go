package metastore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// AlertDestination is somewhere to send alerts.
type AlertDestination struct {
	ID        int64     `db:"id" json:"id"`
	Name      string    `db:"name" json:"name"`
	Kind      string    `db:"kind" json:"kind" enum:"webhook,kafka"`
	Summary   string    `db:"summary" json:"summary" doc:"Host or topic"`
	Config    []byte    `db:"config" json:"-"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
}

// Selector picks events. Empty fields do not restrict.
type Selector struct {
	Events      []string `json:"events,omitempty" doc:"anomaly: open, acknowledged, resolved. session: up, down. route: announce, withdraw"`
	Kinds       []string `json:"kinds,omitempty" doc:"Anomaly kinds"`
	MinSeverity string   `json:"min_severity,omitempty" enum:"info,warning,critical" doc:"Anomalies of at least this severity"`
	Monitors    []int64  `json:"monitors,omitempty" maxItems:"200" doc:"Anomalies that one of these monitors raised"`
	Routers     []string `json:"routers,omitempty" doc:"Router names, for session events"`
	Query       string   `json:"query,omitempty" maxLength:"1000" doc:"Search terms, for route events"`
}

// Cursor is how far a rule has got: an ID, or for routes a time, a sequence
// number and a key.
type Cursor struct {
	CursorAt  time.Time `db:"cursor_at" json:"-"`
	CursorID  uint64    `db:"cursor_id" json:"-"`
	CursorKey uint64    `db:"cursor_key" json:"-"`
}

// AlertRule sends matching events to a destination.
type AlertRule struct {
	ID            int64    `db:"id" json:"id"`
	Name          string   `db:"name" json:"name"`
	Enabled       bool     `db:"enabled" json:"enabled"`
	Source        string   `db:"source" json:"source" enum:"anomaly,session,route"`
	Selector      Selector `db:"selector" json:"selector"`
	DestinationID *int64   `db:"destination_id" json:"destination_id,omitempty" doc:"Without one, alerts show in the web interface only"`
	CreatedBy     string   `db:"created_by" json:"created_by"`
	Cursor
	Delivered    int64      `db:"delivered" json:"delivered" doc:"Events delivered so far"`
	LastDelivery *time.Time `db:"last_delivery" json:"last_delivery,omitempty"`
	Failures     int        `db:"failures" json:"failures" doc:"Failed attempts since the last success"`
	NextAttempt  time.Time  `db:"next_attempt" json:"-"`
	LastError    string     `db:"last_error" json:"last_error,omitempty"`
}

const (
	destinationColumns = "id, name, kind, summary, config, created_at"
	ruleColumns        = "id, name, enabled, source, selector, destination_id, created_by, cursor_at, cursor_id, cursor_key, delivered, last_delivery, failures, next_attempt, last_error"
)

// AlertDestinations lists destinations.
func (s *Store) AlertDestinations(ctx context.Context) ([]AlertDestination, error) {
	return collect[AlertDestination](ctx, s, "SELECT "+destinationColumns+" FROM alert_destinations ORDER BY name")
}

// AlertDestination returns one destination.
func (s *Store) AlertDestination(ctx context.Context, id int64) (AlertDestination, error) {
	return one[AlertDestination](ctx, s, "SELECT "+destinationColumns+" FROM alert_destinations WHERE id = $1", id)
}

// CreateAlertDestination adds a destination. Config must be encrypted.
func (s *Store) CreateAlertDestination(ctx context.Context, d *AlertDestination) (AlertDestination, error) {
	return one[AlertDestination](ctx, s, "INSERT INTO alert_destinations (name, kind, summary, config) VALUES ($1, $2, $3, $4) RETURNING "+destinationColumns,
		d.Name, d.Kind, d.Summary, d.Config)
}

// DeleteAlertDestination removes a destination that no rule uses.
func (s *Store) DeleteAlertDestination(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM alert_destinations WHERE id = $1", id)
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &pe) && pe.Code == "23503":
		return ErrInUse
	case err == nil && tag.RowsAffected() == 0:
		return ErrNotFound
	}
	return wrap("delete destination", err)
}

// AlertRules lists rules.
func (s *Store) AlertRules(ctx context.Context) ([]AlertRule, error) {
	return collect[AlertRule](ctx, s, "SELECT "+ruleColumns+" FROM alert_rules ORDER BY name")
}

// The start position of a rule is "from now on". It also applies when a rule is
// enabled again, so that nobody is woken by what happened in between.
const startAt = `CASE $3 WHEN 'anomaly' THEN (SELECT coalesce(max(id), 0) FROM anomaly_events)
	WHEN 'session' THEN (SELECT coalesce(max(id), 0) FROM peer_events) ELSE 0 END`

// SaveAlertRule adds a rule, or replaces the one with its ID.
func (s *Store) SaveAlertRule(ctx context.Context, r *AlertRule) (AlertRule, error) {
	if r.ID == 0 {
		return one[AlertRule](ctx, s, `INSERT INTO alert_rules (name, enabled, source, selector, destination_id, created_by, cursor_id)
			VALUES ($1, $2, $3, $4, $5, $6, `+startAt+`) RETURNING `+ruleColumns, r.Name, r.Enabled, r.Source, r.Selector, r.DestinationID, r.CreatedBy)
	}
	return one[AlertRule](ctx, s, `UPDATE alert_rules SET name = $1, enabled = $2, source = $3, selector = $4, destination_id = $5,
		cursor_at = CASE WHEN enabled AND source = $3 THEN cursor_at ELSE now() END,
		cursor_id = CASE WHEN enabled AND source = $3 THEN cursor_id ELSE `+startAt+` END,
		failures = 0, next_attempt = now(), last_error = ''
		WHERE id = $6 RETURNING `+ruleColumns, r.Name, r.Enabled, r.Source, r.Selector, r.DestinationID, r.ID)
}

// DeleteAlertRule removes a rule.
func (s *Store) DeleteAlertRule(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM alert_rules WHERE id = $1", id)
}

// AlertLogEntry is an alert that a rule raised.
type AlertLogEntry struct {
	ID          int64     `db:"id" json:"id"`
	RuleID      int64     `db:"rule_id" json:"rule_id"`
	Rule        string    `db:"rule" json:"rule"`
	Destination string    `db:"destination" json:"destination,omitempty"`
	Type        string    `db:"type" json:"type"`
	Status      string    `db:"status" json:"status" enum:"firing,resolved,event"`
	Severity    string    `db:"severity" json:"severity" enum:"info,warning,critical"`
	Title       string    `db:"title" json:"title"`
	Time        time.Time `db:"ts" json:"time"`
	About       string    `db:"about" json:"about"`
	Alike       string    `db:"alike" json:"-"`
	Count       int       `db:"count" json:"count" doc:"Alerts of the same kind in the same minute that this entry stands for"`
	AnomalyID   int64     `db:"anomaly_id" json:"anomaly_id,omitempty"`
}

// alertGroup is what alerts have in common that are shown as one.
const alertGroup = "rule_id, type, severity, alike, date_trunc('minute', ts)"

// AlertLog lists alerts, newest first. One cause can fire for hundreds of
// routers at once, so alerts that are alike count as one.
func (s *Store) AlertLog(ctx context.Context, before int64, limit int) ([]AlertLogEntry, error) {
	// A page looks at the newest rows only, which bounds the work.
	return collect[AlertLogEntry](ctx, s, `WITH near AS (SELECT * FROM alert_log WHERE $1 = 0 OR id < $1 + 20000 ORDER BY id DESC LIMIT 50000),
		grouped AS (SELECT max(id) AS id, count(*)::int AS count FROM near GROUP BY `+alertGroup+`)
		SELECT l.id, rule_id, rule, destination, type, status, severity, title, ts, about, alike, anomaly_id, g.count
		FROM grouped g JOIN alert_log l USING (id) WHERE $1 = 0 OR id < $1 ORDER BY id DESC LIMIT $2`, before, limit)
}

// AlertsLike lists every alert that an entry of the log stands for.
func (s *Store) AlertsLike(ctx context.Context, id int64, limit int) ([]AlertLogEntry, error) {
	return collect[AlertLogEntry](ctx, s, `SELECT id, rule_id, rule, destination, type, status, severity, title, ts, about, alike, anomaly_id, 1 AS count FROM alert_log
		WHERE (`+alertGroup+`) = (SELECT `+alertGroup+` FROM alert_log WHERE id = $1)
		AND ts BETWEEN (SELECT ts FROM alert_log WHERE id = $1) - interval '1 minute' AND (SELECT ts FROM alert_log WHERE id = $1) + interval '1 minute'
		ORDER BY title LIMIT $2`, id, limit)
}

// AdvanceAlertRule moves a rule past what was delivered, and logs it. It does
// nothing if the rule was edited meanwhile, because the edit may have moved the
// cursor.
func (s *Store) AdvanceAlertRule(ctx context.Context, r *AlertRule, to Cursor, delivered int, entries []AlertLogEntry) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE alert_rules SET cursor_at = $4, cursor_id = $5, cursor_key = $7, delivered = delivered + $6, failures = 0, last_error = '',
			last_delivery = CASE WHEN $6 > 0 THEN now() ELSE last_delivery END
			WHERE id = $1 AND cursor_at = $2 AND cursor_id = $3 AND cursor_key = $8`, r.ID, r.CursorAt, r.CursorID, to.CursorAt, to.CursorID, delivered, to.CursorKey, r.CursorKey); err != nil {
			return wrap("advance alert rule", err)
		}
		if len(entries) == 0 {
			return nil
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"alert_log"}, []string{"rule_id", "rule", "destination", "type", "status", "severity", "title", "ts", "about", "alike", "anomaly_id"},
			pgx.CopyFromSlice(len(entries), func(i int) ([]any, error) {
				e := &entries[i]
				return []any{r.ID, r.Name, e.Destination, e.Type, e.Status, e.Severity, e.Title, e.Time, e.About, e.Alike, e.AnomalyID}, nil
			}))
		return wrap("log alerts", err)
	})
}

// DelayAlertRule records a failed delivery.
func (s *Store) DelayAlertRule(ctx context.Context, id int64, delay time.Duration, reason string) error {
	_, err := s.pool.Exec(ctx, "UPDATE alert_rules SET failures = failures + 1, next_attempt = now() + $2::interval, last_error = $3 WHERE id = $1", id, delay, reason)
	return wrap("delay alert rule", err)
}

// AnomalyEvent is a status change of an anomaly.
type AnomalyEvent struct {
	EventID     int64  `db:"event_id"`
	EventStatus string `db:"event_status"`
	Anomaly
}

// Rows with a lower ID can still be uncommitted for a moment, so readers that
// follow an ID leave the newest ones for the next pass.
const settledRow = "stored_at < now() - interval '2 seconds'"

// AnomalyEventsAfter returns status changes in order.
func (s *Store) AnomalyEventsAfter(ctx context.Context, after uint64, limit int) ([]AnomalyEvent, error) {
	return collect[AnomalyEvent](ctx, s, `SELECT e.id AS event_id, e.status AS event_status, a.* FROM anomaly_events e
		JOIN (SELECT `+anomalyColumns+` FROM anomalies) a ON a.id = e.anomaly_id WHERE e.id > $1 AND e.`+settledRow+` ORDER BY e.id LIMIT $2`, after, limit)
}

// PeerEventsAfter returns session changes in order.
func (s *Store) PeerEventsAfter(ctx context.Context, after uint64, limit int) ([]PeerEvent, error) {
	return collect[PeerEvent](ctx, s, `SELECT e.id, e.ts, e.collector, e.peer_id, p.router_name, p.address, p.asn, p.source, p.rib, e.up, e.reason
		FROM peer_events e JOIN peers p ON p.collector = e.collector AND p.id = e.peer_id
		WHERE e.id > $1 AND e.`+settledRow+` ORDER BY e.id LIMIT $2`, after, limit)
}
