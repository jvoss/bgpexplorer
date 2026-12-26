package metastore

import (
	"context"
	"net/netip"
	"time"
)

// AccessRule says what guests or groups may do. The fields after Role count
// only for limited access.
type AccessRule struct {
	ID          int64          `db:"id" json:"id"`
	Name        string         `db:"name" json:"name"`
	Enabled     bool           `db:"enabled" json:"enabled"`
	Guests      bool           `db:"guests" json:"guests" doc:"Applies to whoever did not sign in"`
	Groups      []string       `db:"groups" json:"groups" doc:"Groups of the identity provider. * means everyone who signs in there"`
	Role        string         `db:"role" json:"role" enum:"limited,viewer,operator,admin"`
	Global      bool           `db:"global_table" json:"global" doc:"See the global table, which is the internet as the routers know it"`
	Private     bool           `db:"private_ranges" json:"private" doc:"Also see private and reserved addresses in the global table"`
	Ranges      []netip.Prefix `db:"ranges" json:"ranges" doc:"See only these ranges of the global table. Empty means all"`
	VRFs        []int64        `db:"vrfs" json:"vrfs" doc:"See the routes that these VRFs import"`
	Search      bool           `db:"search" json:"search" doc:"Search and browse, not only look up one address"`
	History     bool           `db:"history" json:"history" doc:"See changes, and routes at a past time"`
	Communities bool           `db:"communities" json:"communities" doc:"See what communities mean, in the words of your own list"`

	UpdatedBy string    `db:"updated_by" json:"updated_by"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

const accessColumns = "id, name, enabled, guests, groups, role, global_table, private_ranges, ranges, vrfs, search, history, communities, updated_by, updated_at"

// AccessRules lists the rules in the order in which they count.
//
// Every request of a guest or of somebody from an identity provider needs
// them, so they are remembered for a moment. A change made through this store
// counts at once, one made through another server within accessFresh. Callers
// must not change the result.
func (s *Store) AccessRules(ctx context.Context) ([]AccessRule, error) {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	if time.Now().Before(s.accessUntil) {
		return s.access, nil
	}
	rs, err := collect[AccessRule](ctx, s, "SELECT "+accessColumns+" FROM access_rules ORDER BY id")
	if err == nil {
		s.access, s.accessUntil = rs, time.Now().Add(accessFresh)
	}
	return rs, err
}

const accessFresh = 2 * time.Second

func (s *Store) forgetAccess() {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	s.accessUntil = time.Time{}
}

// SaveAccessRule adds a rule, or replaces the one with its ID.
func (s *Store) SaveAccessRule(ctx context.Context, r *AccessRule) (AccessRule, error) {
	defer s.forgetAccess()
	args := []any{ //nolint:prealloc // one more at most
		r.Name, r.Enabled, r.Guests, nonNil(r.Groups), r.Role, r.Global, r.Private, nonNil(r.Ranges), nonNil(r.VRFs), r.Search, r.History, r.Communities, r.UpdatedBy,
	}
	if r.ID == 0 {
		return one[AccessRule](ctx, s, `INSERT INTO access_rules (name, enabled, guests, groups, role, global_table, private_ranges, ranges, vrfs, search, history, communities, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING `+accessColumns, args...)
	}
	return one[AccessRule](ctx, s, `UPDATE access_rules SET name = $1, enabled = $2, guests = $3, groups = $4, role = $5, global_table = $6, private_ranges = $7, ranges = $8,
		vrfs = $9, search = $10, history = $11, communities = $12, updated_by = $13, updated_at = now() WHERE id = $14 RETURNING `+accessColumns, append(args, r.ID)...)
}

// DeleteAccessRule removes a rule.
func (s *Store) DeleteAccessRule(ctx context.Context, id int64) error {
	defer s.forgetAccess()
	tag, err := s.pool.Exec(ctx, "DELETE FROM access_rules WHERE id = $1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return wrap("delete access rule", err)
}
