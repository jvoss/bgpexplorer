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

// Users lists accounts.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	return collect[User](ctx, s, "SELECT "+userColumns+" FROM users ORDER BY username")
}

// UserByName finds an account.
func (s *Store) UserByName(ctx context.Context, name string) (User, error) {
	return one[User](ctx, s, "SELECT "+userColumns+" FROM users WHERE username = lower($1)", name)
}

// CreateUser adds an account.
func (s *Store) CreateUser(ctx context.Context, name, hash, role string) (User, error) {
	return one[User](ctx, s, "INSERT INTO users (username, password_hash, role) VALUES (lower($1), $2, $3) RETURNING "+userColumns, name, hash, role)
}

// SaveSSOUser adds or updates the account of somebody the identity provider
// vouches for. A name that another account has gives ErrConflict: the provider
// must not take over accounts that were made here.
func (s *Store) SaveSSOUser(ctx context.Context, subject, name, role string, groups []string) (User, error) {
	return one[User](ctx, s, `INSERT INTO users (username, password_hash, role, subject, groups) VALUES (lower($2), '', $3, $1, $4)
		ON CONFLICT (subject) DO UPDATE SET username = excluded.username, role = excluded.role, groups = excluded.groups RETURNING `+userColumns, subject, name, role, nonNil(groups))
}

// KnownGroups lists the groups that people had when they signed in.
func (s *Store) KnownGroups(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT DISTINCT unnest(groups) AS g FROM users ORDER BY g LIMIT 1000")
	if err != nil {
		return nil, wrap("list groups", err)
	}
	gs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return gs, wrap("list groups", err)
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
		var admins int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM users WHERE role = 'admin' AND NOT disabled AND subject IS NULL").Scan(&admins); err != nil {
			return wrap("count administrators", err)
		}
		if admins == 0 {
			return ErrLastAdmin
		}
		_, err = tx.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1", id)
		return wrap("end sessions", err)
	})
}

// SetPassword replaces a password and ends every session of the account.
func (s *Store) SetPassword(ctx context.Context, id int64, hash string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE users SET password_hash = $2 WHERE id = $1", id, hash)
		if err != nil {
			return wrap("set password", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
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
// idle too long, and marks the session as used.
func (s *Store) SessionUser(ctx context.Context, tokenHash []byte, idle time.Duration) (User, error) {
	return one[User](ctx, s, `WITH used AS (
		  UPDATE sessions SET last_seen = now()
		  WHERE token_hash = $1 AND expires_at > now() AND last_seen > now() - $2::interval RETURNING user_id)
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
	Role       string     `db:"role" json:"role" enum:"viewer,operator"`
	CreatedBy  string     `db:"created_by" json:"created_by"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
	ExpiresAt  time.Time  `db:"expires_at" json:"expires_at"`
	LastUsedAt *time.Time `db:"last_used_at" json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `db:"revoked_at" json:"revoked_at,omitempty"`
}

const keyColumns = "id, name, hint, role, created_by, created_at, expires_at, last_used_at, revoked_at"

// APIKeys lists keys, newest first.
func (s *Store) APIKeys(ctx context.Context) ([]APIKey, error) {
	return collect[APIKey](ctx, s, "SELECT "+keyColumns+" FROM api_keys ORDER BY id DESC")
}

// CreateAPIKey stores a key's hash.
func (s *Store) CreateAPIKey(ctx context.Context, name, hint string, hash []byte, role, by string, expires time.Time) (APIKey, error) {
	return one[APIKey](ctx, s, "INSERT INTO api_keys (name, hint, key_hash, role, created_by, expires_at) VALUES ($1, $2, $3, $4, $5, $6) RETURNING "+keyColumns,
		name, hint, hash, role, by, expires)
}

// UseAPIKey resolves a valid key. Its last use is recorded to the minute, so a
// busy client does not write on every request.
func (s *Store) UseAPIKey(ctx context.Context, hash []byte) (APIKey, error) {
	k, err := one[APIKey](ctx, s, "SELECT "+keyColumns+" FROM api_keys WHERE key_hash = $1 AND revoked_at IS NULL AND expires_at > now()", hash)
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
// newest.
func (s *Store) AuditLog(ctx context.Context, before int64, limit int) ([]AuditEntry, error) {
	return collect[AuditEntry](ctx, s, "SELECT id, ts, actor, action, target, ip, detail FROM audit_log WHERE $1 = 0 OR id < $1 ORDER BY id DESC LIMIT $2", before, limit)
}
