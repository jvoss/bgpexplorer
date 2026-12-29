package metastore

import "github.com/jackc/pgx/v5/pgxpool"

// Pool is for tests that write what another version would.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }
