package metastore

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Neighbor is a router that collectors accept, or a range of them.
type Neighbor struct {
	ID          int64     `db:"id" json:"id"`
	Protocol    string    `db:"protocol" json:"protocol" enum:"bgp,bmp"`
	Name        string    `db:"name" json:"name"`
	Description string    `db:"description" json:"description"`
	Address     string    `db:"address" json:"address"`
	Dynamic     bool      `db:"dynamic" json:"dynamic" doc:"The address is a range, and any router in it may connect"`
	Location    string    `db:"location" json:"location"`
	Collectors  []string  `db:"collectors" json:"collectors" doc:"Empty means all of them"`
	Enabled     bool      `db:"enabled" json:"enabled"`
	ASN         int64     `db:"asn" json:"asn" doc:"0 accepts any"`
	LocalASN    int64     `db:"local_asn" json:"local_asn" doc:"0 uses the one of the collector"`
	Password    []byte    `db:"password" json:"-"`
	HasPassword bool      `db:"has_password" json:"has_password"`
	Families    []string  `db:"families" json:"families" doc:"Empty means all of them"`
	Addresses   []string  `db:"addresses" json:"addresses" doc:"Loopbacks and other next hops of the router"`
	AddPath     bool      `db:"add_path" json:"add_path"`
	HoldTime    int       `db:"hold_time" json:"hold_time" doc:"Seconds, 0 for the default"`
	Connect     bool      `db:"connect" json:"connect" doc:"The collector opens the session"`
	Port        int       `db:"port" json:"port"`
	TTLSecurity int       `db:"ttl_security" json:"ttl_security" doc:"Hops, 0 for off"`
	UpdatedAt   time.Time `db:"updated_at" json:"updated_at"`
}

// Location is a place and the addresses its routers connect from.
type Location struct {
	ID        int64     `db:"id" json:"id"`
	Name      string    `db:"name" json:"name"`
	Ranges    []string  `db:"ranges" json:"ranges"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

const (
	neighborColumns = `id, protocol, name, description, address, address LIKE '%/%' AS dynamic, location, collectors, enabled, asn, local_asn,
		password, password IS NOT NULL AS has_password, families, addresses, add_path, hold_time, connect, port, ttl_security, updated_at`
	locationColumns = "id, name, ranges, updated_at"
	lockNeighbors   = 0x62677078_0003
)

// Neighbors lists every entry.
func (s *Store) Neighbors(ctx context.Context) ([]Neighbor, error) {
	return collect[Neighbor](ctx, s, "SELECT "+neighborColumns+" FROM neighbors ORDER BY name, address, id")
}

// NeighborsFor lists what one collector should accept.
func (s *Store) NeighborsFor(ctx context.Context, collector string) ([]Neighbor, error) {
	return collect[Neighbor](ctx, s, "SELECT "+neighborColumns+" FROM neighbors WHERE enabled AND (collectors = '{}' OR $1 = ANY(collectors)) ORDER BY id", collector)
}

// SaveNeighbors stores entries, all or nothing. One without an ID replaces the
// entry for the same address on the same collectors when replace is set. A nil
// password keeps the one an entry has, an empty one removes it. Two entries for
// one address on one collector are a conflict.
func (s *Store) SaveNeighbors(ctx context.Context, ns []Neighbor, replace bool) ([]Neighbor, error) {
	ids := make([]int64, len(ns))
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockNeighbors); err != nil {
			return wrap("lock neighbors", err)
		}
		for i := range ns {
			var err error
			if ids[i], err = saveNeighbor(ctx, tx, &ns[i], replace); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return collect[Neighbor](ctx, s, "SELECT "+neighborColumns+" FROM neighbors WHERE id = ANY($1) ORDER BY id", ids)
}

func saveNeighbor(ctx context.Context, tx pgx.Tx, n *Neighbor, replace bool) (id int64, err error) {
	slices.Sort(n.Collectors)
	id = n.ID
	if id == 0 && replace {
		err := tx.QueryRow(ctx, "SELECT coalesce(max(id), 0) FROM neighbors WHERE protocol = $1 AND address = $2 AND collectors = $3", n.Protocol, n.Address, n.Collectors).Scan(&id)
		if err != nil {
			return 0, wrap("find neighbor", err)
		}
	}
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM neighbors WHERE protocol = $1 AND address = $2 AND id != $3
		AND (collectors = '{}' OR $4::text[] = '{}' OR collectors && $4))`, n.Protocol, n.Address, id, n.Collectors).Scan(&taken); err != nil {
		return 0, wrap("check neighbor", err)
	}
	if taken {
		return 0, ErrConflict
	}
	args := []any{n.Protocol, n.Name, n.Description, n.Address, n.Location, n.Collectors, n.Enabled, n.ASN, n.LocalASN, n.Families, n.Addresses,
		n.AddPath, n.HoldTime, n.Connect, n.Port, n.TTLSecurity, n.Password, n.Password != nil}
	sql := `INSERT INTO neighbors (protocol, name, description, address, location, collectors, enabled, asn, local_asn, families, addresses,
		add_path, hold_time, connect, port, ttl_security, password)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, CASE WHEN $18 THEN nullif($17::bytea, '') END RETURNING id`
	if id != 0 {
		sql = `UPDATE neighbors SET protocol = $1, name = $2, description = $3, address = $4, location = $5, collectors = $6, enabled = $7, asn = $8,
			local_asn = $9, families = $10, addresses = $11, add_path = $12, hold_time = $13, connect = $14, port = $15, ttl_security = $16,
			password = CASE WHEN $18 THEN nullif($17::bytea, '') ELSE password END, updated_at = clock_timestamp() WHERE id = $19 RETURNING id`
		args = append(args, id)
	}
	return id, wrap("save neighbor", tx.QueryRow(ctx, sql, args...).Scan(&id))
}

// DeleteNeighbor removes an entry.
func (s *Store) DeleteNeighbor(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM neighbors WHERE id = $1", id)
}

// Locations lists places by name.
func (s *Store) Locations(ctx context.Context) ([]Location, error) {
	return collect[Location](ctx, s, "SELECT "+locationColumns+" FROM locations ORDER BY name")
}

// SaveLocations stores places, all or nothing, once check approves of all of
// them together. One without an ID replaces its namesake when replace is set.
func (s *Store) SaveLocations(ctx context.Context, ls []Location, replace bool, check func(all []Location) error) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockNeighbors); err != nil {
			return wrap("lock locations", err)
		}
		for _, l := range ls {
			sql, args := "INSERT INTO locations (name, ranges) VALUES ($1, $2)", []any{l.Name, l.Ranges}
			switch {
			case l.ID != 0:
				sql, args = "UPDATE locations SET name = $1, ranges = $2, updated_at = clock_timestamp() WHERE id = $3", append(args, l.ID)
			case replace:
				sql += " ON CONFLICT (name) DO UPDATE SET ranges = excluded.ranges, updated_at = clock_timestamp()"
			}
			tag, err := tx.Exec(ctx, sql, args...)
			if err != nil {
				return wrap("save location", err)
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}
		rows, err := tx.Query(ctx, "SELECT "+locationColumns+" FROM locations ORDER BY name")
		if err != nil {
			return wrap("list locations", err)
		}
		all, err := pgx.CollectRows(rows, pgx.RowToStructByName[Location])
		if err != nil {
			return wrap("list locations", err)
		}
		return check(all)
	})
}

// DeleteLocation removes a place. Its routers keep their sessions.
func (s *Store) DeleteLocation(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM locations WHERE id = $1", id)
}

// ConfigSent records the configuration a collector was given.
func (s *Store) ConfigSent(ctx context.Context, collector, revision string) error {
	_, err := s.pool.Exec(ctx, "UPDATE collectors SET config_sent = $2 WHERE id = $1 AND config_sent != $2", collector, revision)
	return wrap("record configuration", err)
}

// ConfigReported records the configuration a collector says it uses.
func (s *Store) ConfigReported(ctx context.Context, collector, revision, problem string) error {
	_, err := s.pool.Exec(ctx, "UPDATE collectors SET config_applied = $2, config_problem = $3 WHERE id = $1 AND (config_applied, config_problem) IS DISTINCT FROM ($2, $3)",
		collector, revision, problem)
	return wrap("record configuration", err)
}

// DescribeRouter updates what is known about a router whose sessions stay up.
// locate finds a location for a router that has none.
func (s *Store) DescribeRouter(ctx context.Context, collector, source, router, location string, addresses []string, locate func(name string) string) error {
	type row struct {
		Name string `db:"router_name"`
	}
	names, err := collect[row](ctx, s, "SELECT DISTINCT router_name FROM peers WHERE collector = $1 AND source = $2 AND router = $3", collector, source, router)
	if err != nil {
		return err
	}
	for _, n := range names {
		at := location
		if at == "" {
			at = locate(n.Name)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE peers SET location = $5, addresses = coalesce($6::text[], '{}')
			WHERE collector = $1 AND source = $2 AND router = $3 AND router_name = $4`, collector, source, router, n.Name, at, addresses); err != nil {
			return wrap("describe router", err)
		}
	}
	return nil
}
