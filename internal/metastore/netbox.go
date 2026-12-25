package metastore

import (
	"context"
	"net/netip"
	"time"
)

// NetBox says how to reach the NetBox server of the operator, and what to ask
// it about.
type NetBox struct {
	Enabled   bool           `db:"enabled"`
	URL       string         `db:"url"`
	Token     []byte         `db:"token"` // Encrypted.
	CA        string         `db:"ca"`    // PEM. Empty means the authorities of the system.
	Ranges    []netip.Prefix `db:"ranges"`
	UpdatedBy string         `db:"updated_by"`
	UpdatedAt time.Time      `db:"updated_at"`
}

// NetBox returns the setting. Until somebody turns it on, it is off.
func (s *Store) NetBox(ctx context.Context) (NetBox, error) {
	ns, err := collect[NetBox](ctx, s, "SELECT enabled, url, token, ca, ranges, updated_by, updated_at FROM netbox")
	if err != nil || len(ns) == 0 {
		return NetBox{Ranges: []netip.Prefix{}}, err
	}
	return ns[0], nil
}

// SetNetBox replaces the setting.
func (s *Store) SetNetBox(ctx context.Context, n *NetBox) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO netbox (enabled, url, token, ca, ranges, updated_by) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (one) DO UPDATE SET enabled = excluded.enabled, url = excluded.url, token = excluded.token, ca = excluded.ca,
		ranges = excluded.ranges, updated_by = excluded.updated_by, updated_at = now()`, n.Enabled, n.URL, n.Token, n.CA, nonNil(n.Ranges), n.UpdatedBy)
	return wrap("set NetBox", err)
}
