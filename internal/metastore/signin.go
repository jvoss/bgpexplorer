package metastore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// SignIn is what an administrator decided about signing in.
type SignIn struct {
	Passwords bool       `db:"passwords"`
	UpdatedBy string     `db:"updated_by"`
	UpdatedAt *time.Time `db:"updated_at"`
}

// SignIn returns the decision. Until there is one, passwords work.
func (s *Store) SignIn(ctx context.Context) (SignIn, error) {
	found, err := collect[SignIn](ctx, s, "SELECT passwords, updated_by, updated_at FROM sign_in")
	if err != nil || len(found) == 0 {
		return SignIn{Passwords: true}, err
	}
	return found[0], nil
}

// SetSignIn lets accounts of this site sign in with a password, or stops it and
// ends their sessions. Their API keys stay.
func (s *Store) SetSignIn(ctx context.Context, passwords bool, by string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO sign_in (passwords, updated_by) VALUES ($1, $2)
			ON CONFLICT (one) DO UPDATE SET passwords = excluded.passwords, updated_by = excluded.updated_by, updated_at = now()`, passwords, by); err != nil {
			return wrap("set ways to sign in", err)
		}
		if passwords {
			return nil
		}
		_, err := tx.Exec(ctx, "DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE subject IS NULL)")
		return wrap("end sessions", err)
	})
}
