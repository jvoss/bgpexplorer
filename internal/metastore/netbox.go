package metastore

import (
	"cmp"
	"context"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
)

const defaultPlacesEvery = 60

// NetBox says how to reach the NetBox server of the operator, and what to ask
// it about.
type NetBox struct {
	Enabled bool           `db:"enabled"`
	URL     string         `db:"url"`
	Token   []byte         `db:"token"` // Encrypted.
	CA      string         `db:"ca"`    // PEM. Empty means the authorities of the system.
	Ranges  []netip.Prefix `db:"ranges"`
	// Places is the field that gives routers their location, or empty.
	Places      string    `db:"places"`
	PlacesField string    `db:"places_field"`
	PlacesEvery int       `db:"places_every"` // Minutes between two syncs.
	PlacesError string    `db:"places_error"` // Of the last sync.
	UpdatedBy   string    `db:"updated_by"`
	UpdatedAt   time.Time `db:"updated_at"`
}

// NetBox returns the setting. Until somebody turns it on, it is off.
func (s *Store) NetBox(ctx context.Context) (NetBox, error) {
	ns, err := collect[NetBox](ctx, s, "SELECT enabled, url, token, ca, ranges, places, places_field, places_every, places_error, updated_by, updated_at FROM netbox")
	if err != nil || len(ns) == 0 {
		return NetBox{Ranges: []netip.Prefix{}, PlacesEvery: defaultPlacesEvery}, err
	}
	return ns[0], nil
}

// SetNetBox replaces the setting.
func (s *Store) SetNetBox(ctx context.Context, n *NetBox) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO netbox (enabled, url, token, ca, ranges, updated_by, places, places_field, places_every) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (one) DO UPDATE SET enabled = excluded.enabled, url = excluded.url, token = excluded.token, ca = excluded.ca,
			ranges = excluded.ranges, places = excluded.places, places_field = excluded.places_field, places_every = excluded.places_every, places_error = '', updated_by = excluded.updated_by, updated_at = now()`,
			n.Enabled, n.URL, n.Token, n.CA, nonNil(n.Ranges), n.UpdatedBy, n.Places, n.PlacesField, cmp.Or(n.PlacesEvery, defaultPlacesEvery))
		if err != nil {
			return wrap("set NetBox", err)
		}
		if n.Enabled && n.Places != "" { // All of them are due again.
			_, err = tx.Exec(ctx, "UPDATE router_places SET synced_at = '-infinity'")
			return wrap("renew places", err)
		}
		if _, err = tx.Exec(ctx, "DELETE FROM router_places"); err != nil {
			return wrap("forget places", err)
		}
		return replace(ctx, tx)
	})
}

// placed is SQL for the location of a router. What people set comes first.
func placed(given, router string) string {
	return "coalesce(nullif(" + given + "::text, ''), (SELECT rp.location FROM router_places rp WHERE rp.router = " + router + "), '')"
}

// replace works out the locations of all routers again.
func replace(ctx context.Context, tx pgx.Tx) error {
	at := placed("peers.given_location", "peers.router")
	_, err := tx.Exec(ctx, "UPDATE peers SET location = "+at+" WHERE location != "+at)
	return wrap("place routers", err)
}

// RouterPlace is what is known about where a router is.
type RouterPlace struct {
	Router    string   `db:"router"` // The address it connects from.
	Name      string   `db:"name"`
	Addresses []string `db:"addresses"`
	Given     string   `db:"given"` // By people here.
	Device    string   `db:"device"`
	Location  string   `db:"location"` // By NetBox.
}

// RouterPlaces lists routers whose place was not looked up since a time.
func (s *Store) RouterPlaces(ctx context.Context, before time.Time) ([]RouterPlace, error) {
	return collect[RouterPlace](ctx, s, `SELECT p.router, max(p.router_name) AS name, max(p.given_location) AS given, coalesce(max(rp.device), '') AS device, coalesce(max(rp.location), '') AS location,
		coalesce((SELECT array_agg(DISTINCT a) FROM peers q, unnest(q.addresses) a WHERE q.router = p.router), '{}') AS addresses
		FROM peers p LEFT JOIN router_places rp ON rp.router = p.router
		WHERE rp.router IS NULL OR rp.synced_at < $1 GROUP BY p.router ORDER BY name, p.router`, before)
}

// SavePlaces records what NetBox said about routers.
func (s *Store) SavePlaces(ctx context.Context, ps []RouterPlace) error {
	routers, devices, locations := make([]string, len(ps)), make([]string, len(ps)), make([]string, len(ps))
	for i := range ps {
		routers[i], devices[i], locations[i] = ps[i].Router, ps[i].Device, ps[i].Location
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO router_places (router, device, location) SELECT * FROM unnest($1::text[], $2::text[], $3::text[])
			ON CONFLICT (router) DO UPDATE SET device = excluded.device, location = excluded.location, synced_at = now()`, routers, devices, locations); err != nil {
			return wrap("save places", err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM router_places rp WHERE NOT EXISTS (SELECT 1 FROM peers p WHERE p.router = rp.router)"); err != nil {
			return wrap("forget places", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE netbox SET places_error = '' WHERE places_error != ''"); err != nil {
			return wrap("clear error", err)
		}
		return replace(ctx, tx)
	})
}

// PlacesFailed records why the last sync did not work.
func (s *Store) PlacesFailed(ctx context.Context, why string) error {
	_, err := s.pool.Exec(ctx, "UPDATE netbox SET places_error = $1 WHERE places_error != $1", why)
	return wrap("record failure", err)
}

// PlacesSynced returns when NetBox was last asked for places.
func (s *Store) PlacesSynced(ctx context.Context) (*time.Time, error) {
	var t *time.Time
	err := s.pool.QueryRow(ctx, "SELECT max(synced_at) FROM router_places WHERE synced_at > '-infinity'").Scan(&t)
	return t, wrap("last sync", err)
}
