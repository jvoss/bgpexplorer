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
	Routers     []string `json:"routers,omitempty" doc:"Router names, for session and route events"`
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
	var saved AlertRule
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE alert_rules SET name = $1, enabled = $2, source = $3, selector = $4, destination_id = $5,
			cursor_at = CASE WHEN enabled AND source = $3 THEN cursor_at ELSE now() END,
			cursor_id = CASE WHEN enabled AND source = $3 THEN cursor_id ELSE `+startAt+` END,
			failures = 0, next_attempt = now(), last_error = ''
			WHERE id = $6 RETURNING `+ruleColumns, r.Name, r.Enabled, r.Source, r.Selector, r.DestinationID, r.ID)
		if err != nil {
			return wrap("save alert rule", err)
		}
		if saved, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[AlertRule]); err != nil {
			return wrap("save alert rule", err)
		}
		// Where it does not watch any more, nobody else would report the end.
		_, err = tx.Exec(ctx, closeSent+"rule_id = $1 AND (NOT $2 OR destination_id IS DISTINCT FROM $3 OR split_part(event->>'type', '.', 1) != $4)",
			r.ID, r.Enabled, r.DestinationID, r.Source)
		return wrap("close alerts", err)
	})
	return saved, err
}

// DeleteAlertRule removes a rule, and with clear also what the page shows of it.
func (s *Store) DeleteAlertRule(ctx context.Context, id int64, clear bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM alert_rules WHERE id = $1", id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err == nil {
			_, err = tx.Exec(ctx, closeSent+"rule_id = $1", id)
		}
		if err == nil && clear {
			_, err = tx.Exec(ctx, "DELETE FROM alert_log WHERE rule_id = $1", id)
		}
		return wrap("delete alert rule", err)
	})
}

const closeSent = "UPDATE sent_alerts SET close_since = now(), next_attempt = now() WHERE close_since IS NULL AND "

// SentAlert is what a destination was told about one thing.
type SentAlert struct {
	RuleID        int64  `db:"rule_id"`
	DestinationID int64  `db:"destination_id"`
	About         string `db:"about"`
	Event         []byte `db:"event"`
	Over          bool   `db:"-"` // The destination knows that it is over.
}

// sent remembers what is open at the destination of a rule. The rule may have
// been paused or deleted while the alerts were on their way.
func sent(ctx context.Context, tx pgx.Tx, r *AlertRule, as []SentAlert) error {
	b := &pgx.Batch{}
	for i := range as {
		if as[i].Over {
			b.Queue("DELETE FROM sent_alerts WHERE rule_id = $1 AND destination_id = $2 AND about = $3", r.ID, r.DestinationID, as[i].About)
			continue
		}
		b.Queue(`INSERT INTO sent_alerts (rule_id, destination_id, about, event, close_since)
			SELECT $1, $2, $3, $4, CASE WHEN NOT EXISTS (SELECT 1 FROM alert_rules WHERE id = $1 AND enabled AND destination_id = $2) THEN now() END
			WHERE EXISTS (SELECT 1 FROM alert_destinations WHERE id = $2)
			ON CONFLICT (rule_id, destination_id, about) DO UPDATE SET event = excluded.event, close_since = excluded.close_since, next_attempt = now()`,
			r.ID, r.DestinationID, as[i].About, as[i].Event)
	}
	return wrap("remember sent alerts", tx.SendBatch(ctx, b).Close())
}

// AlertsToClose returns what destinations still have to be told is over.
func (s *Store) AlertsToClose(ctx context.Context, limit int) ([]SentAlert, error) {
	return collect[SentAlert](ctx, s, `SELECT rule_id, destination_id, about, event FROM sent_alerts
		WHERE close_since IS NOT NULL AND next_attempt <= now() ORDER BY next_attempt, destination_id LIMIT $1`, limit)
}

// AlertsClosed forgets alerts whose end a destination knows.
func (s *Store) AlertsClosed(ctx context.Context, as []SentAlert) error {
	b := &pgx.Batch{}
	for i := range as {
		b.Queue("DELETE FROM sent_alerts WHERE rule_id = $1 AND destination_id = $2 AND about = $3 AND close_since IS NOT NULL", as[i].RuleID, as[i].DestinationID, as[i].About)
	}
	return wrap("close alerts", s.pool.SendBatch(ctx, b).Close())
}

// DelayClosing waits before a destination is tried again. What it could not be
// told for a day is given up, and returned as a number.
func (s *Store) DelayClosing(ctx context.Context, destination int64, delay time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, "DELETE FROM sent_alerts WHERE destination_id = $1 AND close_since < now() - interval '1 day'", destination)
	if err != nil {
		return 0, wrap("give up closing alerts", err)
	}
	_, err = s.pool.Exec(ctx, "UPDATE sent_alerts SET next_attempt = now() + $2::interval WHERE destination_id = $1 AND close_since IS NOT NULL", destination, delay)
	return tag.RowsAffected(), wrap("delay closing alerts", err)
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

// AlertLog lists alerts, newest first, of one rule or of all. One cause can fire
// for hundreds of routers at once, so alerts that are alike count as one.
func (s *Store) AlertLog(ctx context.Context, rule, before int64, limit int) ([]AlertLogEntry, error) {
	of := "$3 = 0"
	if rule != 0 {
		of = "rule_id = $3" // Its own query, so that it uses the index.
	}
	// A page looks at the newest rows only, which bounds the work.
	return collect[AlertLogEntry](ctx, s, `WITH near AS (SELECT * FROM alert_log WHERE `+of+` AND ($1 = 0 OR id < $1 + 20000) ORDER BY id DESC LIMIT 50000),
		grouped AS (SELECT max(id) AS id, count(*)::int AS count FROM near GROUP BY `+alertGroup+`)
		SELECT l.id, rule_id, rule, destination, type, status, severity, title, ts, about, alike, anomaly_id, g.count
		FROM grouped g JOIN alert_log l USING (id) WHERE $1 = 0 OR id < $1 ORDER BY id DESC LIMIT $2`, before, limit, rule)
}

// ClearAlerts removes alerts from the log up to an ID, of one rule or of all, so
// that what came since somebody looked stays.
func (s *Store) ClearAlerts(ctx context.Context, rule, until int64) (int64, error) {
	tag, err := s.pool.Exec(ctx, "DELETE FROM alert_log WHERE id <= $1 AND ($2 = 0 OR rule_id = $2)", until, rule)
	return tag.RowsAffected(), wrap("clear alerts", err)
}

// ClearAlertsLike removes an entry of the log with all that it stands for.
func (s *Store) ClearAlertsLike(ctx context.Context, id int64) error {
	return s.exec(ctx, `DELETE FROM alert_log WHERE `+likeEntry, id)
}

const likeEntry = `(` + alertGroup + `) = (SELECT ` + alertGroup + ` FROM alert_log WHERE id = $1)
		AND ts BETWEEN (SELECT ts FROM alert_log WHERE id = $1) - interval '1 minute' AND (SELECT ts FROM alert_log WHERE id = $1) + interval '1 minute'`

// AlertsLike lists every alert that an entry of the log stands for.
func (s *Store) AlertsLike(ctx context.Context, id int64, limit int) ([]AlertLogEntry, error) {
	return collect[AlertLogEntry](ctx, s, `SELECT id, rule_id, rule, destination, type, status, severity, title, ts, about, alike, anomaly_id, 1 AS count FROM alert_log
		WHERE `+likeEntry+` ORDER BY title LIMIT $2`, id, limit)
}

// AdvanceAlertRule moves a rule past what was delivered, and logs it. It does
// nothing if the rule was edited meanwhile, because the edit may have moved the
// cursor.
func (s *Store) AdvanceAlertRule(ctx context.Context, r *AlertRule, to Cursor, delivered int, entries []AlertLogEntry, told []SentAlert) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE alert_rules SET cursor_at = $4, cursor_id = $5, cursor_key = $7, delivered = delivered + $6, failures = 0, last_error = '',
			last_delivery = CASE WHEN $6 > 0 THEN now() ELSE last_delivery END
			WHERE id = $1 AND cursor_at = $2 AND cursor_id = $3 AND cursor_key = $8`, r.ID, r.CursorAt, r.CursorID, to.CursorAt, to.CursorID, delivered, to.CursorKey, r.CursorKey); err != nil {
			return wrap("advance alert rule", err)
		}
		if err := sent(ctx, tx, r, told); err != nil {
			return err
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
