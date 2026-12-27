package metastore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// User is an account.
type User struct {
	ID           int64      `db:"id" json:"id"`
	Username     string     `db:"username" json:"username"`
	PasswordHash string     `db:"password_hash" json:"-"`
	Role         string     `db:"role" json:"role" enum:"limited,viewer,operator,admin"`
	Disabled     bool       `db:"disabled" json:"disabled"`
	SSO          bool       `db:"sso" json:"sso" doc:"Signs in through the identity provider, which also decides the role"`
	Groups       []string   `db:"groups" json:"groups" doc:"What the identity provider said at the last sign-in"`
	CreatedAt    time.Time  `db:"created_at" json:"created_at"`
	LastLoginAt  *time.Time `db:"last_login_at" json:"last_login_at,omitempty"`
}

const userColumns = "id, username, password_hash, role, disabled, subject IS NOT NULL AS sso, groups, created_at, last_login_at"

// UserByName finds an account.
func (s *Store) UserByName(ctx context.Context, name string) (User, error) {
	return one[User](ctx, s, "SELECT "+userColumns+" FROM users WHERE username = lower($1)", name)
}

// CreateUser adds an account.
func (s *Store) CreateUser(ctx context.Context, name, hash, role string) (User, error) {
	return one[User](ctx, s, "INSERT INTO users (username, password_hash, role) VALUES (lower($1), $2, $3) RETURNING "+userColumns, name, hash, role)
}

// CreateFirstUser adds an account if there is none at all, and says whether it
// did. Of several servers that start at once, one does.
func (s *Store) CreateFirstUser(ctx context.Context, name, hash, role string) (bool, error) {
	var made bool
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return wrap("lock users", err)
		}
		tag, err := tx.Exec(ctx, "INSERT INTO users (username, password_hash, role) SELECT lower($1), $2, $3 WHERE NOT EXISTS (SELECT 1 FROM users)", name, hash, role)
		made = err == nil && tag.RowsAffected() == 1
		return wrap("create first user", err)
	})
	return made, err
}

// HasUsers says whether there is any account.
func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var has bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&has)
	return has, wrap("look for users", err)
}

// SaveSSOUser adds or updates the account of somebody the identity provider
// vouches for. A name that another account has gives ErrConflict: the provider
// must not take over accounts that were made here.
func (s *Store) SaveSSOUser(ctx context.Context, subject, name, role string, groups []string) (User, error) {
	return one[User](ctx, s, `INSERT INTO users (username, password_hash, role, subject, groups) VALUES (lower($2), '', $3, $1, $4)
		ON CONFLICT (subject) DO UPDATE SET username = excluded.username, role = excluded.role, groups = excluded.groups RETURNING `+userColumns, subject, name, role, nonNil(groups))
}

// ErrLastAdmin protects against locking everyone out. Administrators of an
// identity provider do not count, because it can be down.
var ErrLastAdmin = fmt.Errorf("%w: at least one enabled administrator must remain", ErrConflict)

// UpdateUser changes a role or disables an account, ending its sessions. The
// role of people of an identity provider follows from their groups.
func (s *Store) UpdateUser(ctx context.Context, id int64, role string, disabled bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Serializes concurrent demotions, which could each see another admin.
		if _, err := tx.Exec(ctx, "LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return wrap("lock users", err)
		}
		tag, err := tx.Exec(ctx, "UPDATE users SET role = CASE WHEN subject IS NULL AND $2 <> 'limited' THEN $2 ELSE role END, disabled = $3 WHERE id = $1", id, role, disabled)
		if err != nil {
			return wrap("update user", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		var last bool
		if err := tx.QueryRow(ctx, `SELECT (SELECT subject IS NULL FROM users WHERE id = $1)
			AND NOT EXISTS (SELECT 1 FROM users WHERE role = 'admin' AND NOT disabled AND subject IS NULL)`, id).Scan(&last); err != nil {
			return wrap("count administrators", err)
		}
		if last {
			return ErrLastAdmin
		}
		_, err = tx.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1", id)
		return wrap("end sessions", err)
	})
}

// SetPassword replaces a password and ends every session of the account. Its API
// keys stay unless keys is set.
func (s *Store) SetPassword(ctx context.Context, id int64, hash string, keys bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE users SET password_hash = $2 WHERE id = $1", id, hash)
		if err != nil {
			return wrap("set password", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if keys {
			if _, err := tx.Exec(ctx, "UPDATE api_keys SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL", id); err != nil {
				return wrap("revoke keys", err)
			}
		}
		_, err = tx.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1", id)
		return wrap("end sessions", err)
	})
}

// CreateSession records a login.
func (s *Store) CreateSession(ctx context.Context, userID int64, tokenHash []byte, expires time.Time) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM sessions WHERE expires_at < now()"); err != nil {
			return wrap("expire sessions", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE users SET last_login_at = now() WHERE id = $1", userID); err != nil {
			return wrap("record login", err)
		}
		_, err := tx.Exec(ctx, "INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)", tokenHash, userID, expires)
		return wrap("create session", err)
	})
}

// SessionUser returns the account behind a session that is neither expired nor
// idle too long. It marks the session as used, but at most once a minute, so
// that a busy page does not write on every request.
func (s *Store) SessionUser(ctx context.Context, tokenHash []byte, idle time.Duration) (User, error) {
	return one[User](ctx, s, `WITH used AS (
		  SELECT user_id FROM sessions WHERE token_hash = $1 AND expires_at > now() AND last_seen > now() - $2::interval),
		touched AS (
		  UPDATE sessions SET last_seen = now()
		  WHERE token_hash = $1 AND EXISTS (SELECT 1 FROM used) AND last_seen < now() - interval '1 minute')
		SELECT `+userColumns+` FROM users WHERE id = (SELECT user_id FROM used) AND NOT disabled`, tokenHash, idle)
}

// DeleteSession logs out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE token_hash = $1", tokenHash)
	return wrap("delete session", err)
}

// APIKey is a credential for another system.
type APIKey struct {
	ID         int64      `db:"id" json:"id"`
	Name       string     `db:"name" json:"name"`
	Hint       string     `db:"hint" json:"hint" doc:"First characters of the key, to tell keys apart"`
	Role       string     `db:"role" json:"role" enum:"viewer,operator" doc:"For a personal key, the most it can do. It never does more than its owner"`
	UserID     *int64     `db:"user_id" json:"-"`
	Personal   bool       `db:"personal" json:"personal" doc:"Belongs to created_by and follows their access"`
	CreatedBy  string     `db:"created_by" json:"created_by"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
	ExpiresAt  *time.Time `db:"expires_at" json:"expires_at,omitempty" doc:"Missing if the key never expires"`
	LastUsedAt *time.Time `db:"last_used_at" json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `db:"revoked_at" json:"revoked_at,omitempty"`
}

const keyColumns = "id, name, hint, role, user_id, user_id IS NOT NULL AS personal, created_by, created_at, expires_at, last_used_at, revoked_at"

// APIKeys returns keys with an ID below before, newest first. Zero starts at
// the newest. State is usable, ended or empty.
func (s *Store) APIKeys(ctx context.Context, text, state string, before int64, limit int) ([]APIKey, error) {
	if text != "" {
		text = "%" + escapeLike.Replace(text) + "%"
	}
	return collect[APIKey](ctx, s, "SELECT "+keyColumns+` FROM api_keys WHERE ($1 = '' OR name ILIKE $1 OR created_by ILIKE $1 OR hint LIKE $1)
		AND ($2 = '' OR (revoked_at IS NULL AND coalesce(expires_at > now(), true)) = ($2 = 'usable')) AND ($3 = 0 OR id < $3) ORDER BY id DESC LIMIT $4`, text, state, before, limit)
}

// CreateAPIKey stores a key's hash. Without an expiry, it lasts until somebody
// revokes it. Name, Hint, Role, UserID, CreatedBy and ExpiresAt of k count.
func (s *Store) CreateAPIKey(ctx context.Context, k *APIKey, hash []byte) (APIKey, error) {
	return one[APIKey](ctx, s, "INSERT INTO api_keys (name, hint, key_hash, role, user_id, created_by, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING "+keyColumns,
		k.Name, k.Hint, hash, k.Role, k.UserID, k.CreatedBy, k.ExpiresAt)
}

// PersonalKeys lists the usable keys of an account, newest first.
func (s *Store) PersonalKeys(ctx context.Context, userID int64) ([]APIKey, error) {
	return collect[APIKey](ctx, s, "SELECT "+keyColumns+` FROM api_keys
		WHERE user_id = $1 AND revoked_at IS NULL AND coalesce(expires_at > now(), true) ORDER BY id DESC`, userID)
}

// RevokePersonalKey disables a key if it belongs to the account.
func (s *Store) RevokePersonalKey(ctx context.Context, userID, id int64) error {
	return s.exec(ctx, "UPDATE api_keys SET revoked_at = now() WHERE id = $2 AND user_id = $1 AND revoked_at IS NULL", userID, id)
}

// UseAPIKey resolves a valid key. Its last use is recorded to the minute, so a
// busy client does not write on every request.
func (s *Store) UseAPIKey(ctx context.Context, hash []byte) (APIKey, error) {
	k, err := one[APIKey](ctx, s, "SELECT "+keyColumns+" FROM api_keys WHERE key_hash = $1 AND revoked_at IS NULL AND coalesce(expires_at > now(), true)", hash)
	if err != nil {
		return k, err
	}
	if k.LastUsedAt == nil || time.Since(*k.LastUsedAt) > time.Minute {
		_, err = s.pool.Exec(ctx, "UPDATE api_keys SET last_used_at = now() WHERE id = $1", k.ID)
	}
	return k, wrap("record key use", err)
}

// RevokeAPIKey disables a key for good.
func (s *Store) RevokeAPIKey(ctx context.Context, id int64) error {
	return s.exec(ctx, "UPDATE api_keys SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL", id)
}

// AuditEntry records who did what.
type AuditEntry struct {
	ID     int64           `db:"id" json:"id"`
	Time   time.Time       `db:"ts" json:"time"`
	Actor  string          `db:"actor" json:"actor"`
	Action string          `db:"action" json:"action"`
	Target string          `db:"target" json:"target"`
	IP     string          `db:"ip" json:"ip"`
	Detail json.RawMessage `db:"detail" json:"detail"`
}

// Audit appends to the audit log.
func (s *Store) Audit(ctx context.Context, actor, action, target, ip string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	_, err := s.pool.Exec(ctx, "INSERT INTO audit_log (actor, action, target, ip, detail) VALUES ($1, $2, $3, $4, $5)", actor, action, target, ip, detail)
	return wrap("write audit log", err)
}

// AuditLog returns entries older than before, newest first. Zero starts at the
// newest. Who and action restrict it, unless they are empty.
func (s *Store) AuditLog(ctx context.Context, who, action string, before int64, limit int) ([]AuditEntry, error) {
	return collect[AuditEntry](ctx, s, `SELECT id, ts, actor, action, target, ip, detail FROM audit_log
		WHERE ($1 = 0 OR id < $1) AND ($3 = '' OR actor = $3) AND ($4 = '' OR action = $4) ORDER BY id DESC LIMIT $2`, before, limit, who, action)
}
