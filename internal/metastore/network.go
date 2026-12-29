package metastore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Collector is a registered collector.
type Collector struct {
	ID          string    `db:"id" json:"id"`
	Location    string    `db:"location" json:"location"`
	Version     string    `db:"version" json:"version"`
	RemoteAddr  string    `db:"remote_addr" json:"remote_address"`
	BootID      int64     `db:"boot_id" json:"-"`
	ConnectedAt time.Time `db:"connected_at" json:"connected_at"`
	LastSeen    time.Time `db:"last_seen" json:"last_seen"`
	Connected   bool      `db:"connected" json:"connected"`
	ConfigState string    `db:"config_state" json:"config_state" enum:"applied,problem,pending,failed" doc:"Whether the collector uses what is set here. problem: it does, but something does not work"`
	Problem     string    `db:"config_problem" json:"config_problem,omitempty"`
	Refused     string    `db:"refused" json:"refused,omitempty" doc:"Why the server refuses the collector"`
	Stream      string    `db:"-" json:"-"`
	Joined      bool      `db:"joined" json:"joined" doc:"It has a key of its own, and its settings come from here"`
	OwnSettings bool      `db:"own_settings" json:"own_settings,omitempty" doc:"What it does stands in a file of its own, or in the values of the chart"`
	Fingerprint string    `db:"fingerprint" json:"fingerprint,omitempty" doc:"Of its key"`
	Certified   bool      `db:"certified" json:"-"` // One with a certificate had this name at some time.
	Revoked     bool      `db:"revoked" json:"revoked" doc:"Its access was withdrawn"`
	ASN         int64     `db:"asn" json:"asn,omitempty"`
	RouterID    string    `db:"router_id" json:"router_id,omitempty"`
	Listen      []string  `db:"listen" json:"listen,omitempty"`
	BGPPort     int       `db:"bgp_port" json:"bgp_port,omitempty"`
	BMPPort     int       `db:"bmp_port" json:"bmp_port,omitempty"`
	MaxPrefixes int       `db:"max_prefixes" json:"max_prefixes,omitempty"`
}

// Collectors lists collectors. One that has not been heard from recently
// counts as disconnected even if the server that held its stream died.
func (s *Store) Collectors(ctx context.Context) ([]Collector, error) {
	return collect[Collector](ctx, s, `SELECT id, location, version, remote_addr, boot_id, connected_at, last_seen,
		connected AND last_seen > now() - interval '90 seconds' AS connected, config_problem, refused,
		joined, own_settings, certified, revoked_at IS NOT NULL AS revoked, asn, router_id, listen, bgp_port, bmp_port, max_prefixes,
		coalesce((SELECT fingerprint FROM collector_keys k WHERE k.collector = c.id), '') AS fingerprint,
		CASE WHEN config_sent = config_applied THEN CASE WHEN config_problem = '' THEN 'applied' ELSE 'problem' END WHEN config_problem != '' THEN 'failed' ELSE 'pending' END AS config_state FROM collectors c ORDER BY id`)
}

// lockStreams is the first half of a lock that each collector has.
const lockStreams int32 = 0x62677078

// CollectorOnline registers a stream. Whether the collector may have one is
// decided here once more, because it may have been revoked a moment ago.
func (s *Store) CollectorOnline(ctx context.Context, c *Collector) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := lockStream(ctx, tx, c.ID); err != nil {
			return err
		}
		var revoked, joined bool
		err := tx.QueryRow(ctx, "SELECT revoked_at IS NOT NULL, joined FROM collectors WHERE id = $1 FOR UPDATE", c.ID).Scan(&revoked, &joined)
		switch {
		case errors.Is(err, pgx.ErrNoRows) && c.Joined:
			return ErrNotFound
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return wrap("find collector", err)
		case revoked || (joined && !c.Joined):
			return ErrRevoked
		}
		if err := admit(ctx, tx, c.ID, c.BootID); err != nil {
			return err
		}
		if c.Joined {
			_, err = tx.Exec(ctx, `UPDATE collectors SET version = $2, remote_addr = $3, boot_id = greatest(boot_id, $4), connected_at = now(), last_seen = now(),
				connected = true, stream = $5, refused = '', own_settings = $6, location = CASE WHEN $6 THEN $7 ELSE location END WHERE id = $1`,
				c.ID, c.Version, c.RemoteAddr, c.BootID, c.Stream, c.OwnSettings, c.Location)
			return wrap("register collector", err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO collectors (id, location, version, remote_addr, boot_id, stream, certified) VALUES ($1, $2, $3, $4, $5, $6, true)
			ON CONFLICT (id) DO UPDATE SET location = excluded.location, version = excluded.version, remote_addr = excluded.remote_addr,
			  boot_id = greatest(collectors.boot_id, excluded.boot_id), connected_at = now(), last_seen = now(), connected = true,
			  stream = excluded.stream, refused = '', certified = true`,
			c.ID, c.Location, c.Version, c.RemoteAddr, c.BootID, c.Stream)
		return wrap("register collector", err)
	})
}

// CollectorSeen refreshes a collector's heartbeat. It returns ErrNotFound for a
// stream that a newer one has replaced.
func (s *Store) CollectorSeen(ctx context.Context, id, stream string) error {
	return s.exec(ctx, "UPDATE collectors SET last_seen = now(), connected = true WHERE id = $1 AND stream = $2 AND revoked_at IS NULL", id, stream)
}

// CollectorOffline records the end of a stream. It returns ErrNotFound for one
// that a newer one has replaced.
func (s *Store) CollectorOffline(ctx context.Context, id, stream string) error {
	found := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// The start of the stream may still be on its way to the disk. Without
		// waiting for it, there would be nothing to end yet.
		if err := lockStream(ctx, tx, id); err != nil {
			return err
		}
		// What it sent may be withdrawn from now on.
		if _, err := tx.Exec(ctx, "UPDATE collector_purges SET stream = '' WHERE collector = $1 AND stream = $2", id, stream); err != nil {
			return wrap("record end of stream", err)
		}
		tag, err := tx.Exec(ctx, "UPDATE collectors SET connected = false WHERE id = $1 AND stream = $2", id, stream)
		found = tag.RowsAffected() > 0
		return wrap("record end of stream", err)
	})
	if err == nil && !found {
		return ErrNotFound
	}
	return err
}

// lockStream lets the start and the end of the streams of one collector
// happen one after the other. A lock on its row would not do: a new collector
// has none yet.
func lockStream(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, hashtext($2))", lockStreams, id)
	return wrap("lock streams", err)
}

// CollectorBehind notes that a collector still sends what waited for long.
func (s *Store) CollectorBehind(ctx context.Context, id string) error {
	return s.exec(ctx, "UPDATE collectors SET behind_at = now() WHERE id = $1", id)
}

// CollectorRefused records why a collector may not deliver.
func (s *Store) CollectorRefused(ctx context.Context, id, why string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO collectors (id, boot_id, connected, refused) VALUES ($1, 0, false, $2)
		ON CONFLICT (id) DO UPDATE SET refused = excluded.refused`, id, why)
	return wrap("record refusal", err)
}

// Unstorable reports whether an error comes from the data itself, so that
// trying again cannot help.
func Unstorable(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "54"))
}

// Peer is one monitored RIB.
type Peer struct {
	Collector   string    `db:"collector" json:"collector"`
	ID          string    `db:"id" json:"id"`
	Source      string    `db:"source" json:"source" enum:"bgp,bmp"`
	Router      string    `db:"router" json:"router"`
	RouterName  string    `db:"router_name" json:"router_name"`
	Reported    string    `db:"reported_name" json:"reported_name" doc:"What its entry or the router itself says. It differs from router_name when somebody gave the router another name"`
	Address     string    `db:"address" json:"address"`
	ASN         int64     `db:"asn" json:"asn"`
	LocalASN    int64     `db:"local_asn" json:"local_asn"`
	BGPID       string    `db:"bgp_id" json:"bgp_id"`
	VRFRD       string    `db:"vrf_rd" json:"vrf_rd,omitempty"`
	VRFName     string    `db:"vrf_name" json:"vrf_name,omitempty" doc:"What the router calls the VRF, if it says so"`
	Description string    `db:"description" json:"description,omitempty" doc:"What the configuration of the router says about the neighbor, if the router reports it"`
	Software    string    `db:"software" json:"software,omitempty" doc:"What the router says it runs"`
	RIB         string    `db:"rib" json:"rib"`
	Families    []string  `db:"families" json:"families"`
	Addresses   []string  `db:"addresses" json:"addresses" doc:"Other addresses of the router, from the collector configuration"`
	Location    string    `db:"location" json:"location,omitempty" doc:"Where the router stands, if anybody said so: on its entry under Collectors, by a location's address ranges, or in NetBox"`
	Up          bool      `db:"up" json:"up"`
	Since       time.Time `db:"since" json:"since"`
	SessionID   int64     `db:"session_id" json:"-"`
	// TableID is the session that began the table, which can go on after a short
	// break. Routes are stored under it.
	TableID    int64      `db:"current_table" json:"-"`
	HeldSince  *time.Time `db:"kept_since" json:"held_since,omitempty" doc:"The session is down since then, and its last known routes are kept in case the router returns soon"`
	Flaps      int64      `db:"flaps" json:"flaps" doc:"Times the session has gone down"`
	DownReason string     `db:"down_reason" json:"down_reason,omitempty"`
	Synced     bool       `db:"synced" json:"synced" doc:"False while the initial table is still arriving"`
	Speaker    string     `db:"speaker" json:"speaker" doc:"Collector whose copy of this view is used. Another one than collector means that this copy is on standby"`
	LiveCopies int64      `db:"live_copies" json:"live_copies" doc:"Collectors that see this view now"`
}

// Neighbor describes whom a router talks to in a session that it reports over
// BMP. It is empty for a session with a collector and for the router's own table.
func (p *Peer) Neighbor() string { return neighbor(p.Source, p.RIB, p.Address, p.ASN) }

func neighbor(source, rib, address string, asn int64) string {
	if source != "bmp" || rib == "loc-rib" || address == "" {
		return ""
	}
	return fmt.Sprintf("AS%d (%s)", asn, address)
}

// session names a session in a sentence.
func session(router, neighbor string) string {
	if neighbor == "" {
		return "Session with " + router
	}
	return "Session of " + router + " with " + neighbor
}

// Session names the session in a sentence.
func (p *Peer) Session() string { return session(p.RouterName, p.Neighbor()) }

// Session names the session in a sentence.
func (e *PeerEvent) Session() string {
	return session(e.RouterName, neighbor(e.Source, e.RIB, e.Address, e.ASN))
}

// Standby reports whether another collector's copy of this view is in use.
func (p *Peer) Standby() bool { return p.Speaker != "" && p.Speaker != p.Collector }

// Is reports whether somebody who writes this name or address means the router.
func (p *Peer) Is(who string) bool {
	return who == p.RouterName || who == p.Router || slices.Contains(p.Addresses, who) ||
		(who == p.BGPID && who != "" && (p.Source == "bgp" || p.RIB == "loc-rib")) // Otherwise that of a neighbor.
}

// Copy names one collector's record of a view.
type Copy struct {
	Collector string `db:"collector"`
	PeerID    string `db:"id"`
}

// Standbys lists the copies that repeat what another collector records, now or
// at a past time. Those of collectors that were removed since still have rows in
// history.
func (s *Store) Standbys(ctx context.Context, at time.Time) ([]Copy, error) {
	if at.IsZero() {
		return collect[Copy](ctx, s, "SELECT collector, id FROM peer_views WHERE speaker != collector ORDER BY collector, id")
	}
	return collect[Copy](ctx, s, `SELECT p.collector, p.id FROM peers p JOIN LATERAL (
		SELECT collector FROM speakers s WHERE s.view = p.view AND s.since <= $1 ORDER BY since DESC LIMIT 1) s ON s.collector != p.collector
		UNION SELECT s.collector, s.peer_id FROM speakers s JOIN LATERAL (
		SELECT collector FROM speakers x WHERE x.view = s.view AND x.since <= $1 ORDER BY since DESC LIMIT 1) x ON x.collector != s.collector
		WHERE s.since <= $1 AND NOT EXISTS (SELECT 1 FROM peers p WHERE p.collector = s.collector AND p.id = s.peer_id)
		ORDER BY 1, 2`, at)
}

// StandbyPeers returns the IDs of one collector's peers that are on standby.
func (s *Store) StandbyPeers(ctx context.Context, collector string) (map[string]bool, error) {
	cs, err := collect[Copy](ctx, s, `SELECT p.collector, p.id FROM peers p JOIN LATERAL (
		SELECT collector FROM speakers s WHERE s.view = p.view ORDER BY since DESC LIMIT 1) s ON s.collector != p.collector
		WHERE p.collector = $1`, collector)
	out := make(map[string]bool, len(cs))
	for _, c := range cs {
		out[c.PeerID] = true
	}
	return out, err
}

const live = "%[1]s.up AND EXISTS (SELECT 1 FROM collectors c WHERE c.id = %[1]s.collector AND c.connected AND c.last_seen > now() - interval '90 seconds')"

// ElectFor does what Elect does for the view of one peer only, and reports
// whether that peer is on standby.
func (s *Store) ElectFor(ctx context.Context, collector, peerID string) (standby bool, err error) {
	if err := s.elect(ctx, "view = (SELECT view FROM peers WHERE collector = $1 AND id = $2)", collector, peerID); err != nil {
		return false, err
	}
	err = s.pool.QueryRow(ctx, "SELECT coalesce((SELECT speaker != collector FROM peer_views WHERE collector = $1 AND id = $2 AND view = (SELECT view FROM peers WHERE collector = $1 AND id = $2)), false)",
		collector, peerID).Scan(&standby)
	return standby, wrap("look for the speaker", err)
}

// Elect names a speaker for every view that has none, or whose speaker no
// longer sees it while another collector does. A returning collector does not
// take over again.
func (s *Store) Elect(ctx context.Context) error { return s.elect(ctx, "true") }

func (s *Store) elect(ctx context.Context, which string, args ...any) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO speakers (view, since, collector, peer_id, recorded)
		SELECT c.view, clock_timestamp(), c.collector, c.id, s.collector IS NULL
		FROM (SELECT DISTINCT ON (view) view, collector, id, live FROM (SELECT p.*, `+fmt.Sprintf(live, "p")+` AS live FROM peers p WHERE `+which+`) p
		      ORDER BY view, live DESC, synced DESC, since, collector) c
		LEFT JOIN LATERAL (SELECT collector FROM speakers s WHERE s.view = c.view ORDER BY since DESC LIMIT 1) s ON true
		WHERE s.collector IS NULL OR (c.live AND c.collector != s.collector AND NOT EXISTS (
		  SELECT 1 FROM peers p WHERE p.view = c.view AND p.collector = s.collector AND `+fmt.Sprintf(live, "p")+`))
		ON CONFLICT DO NOTHING`, args...)
	return wrap("elect speakers", err)
}

// Handover is a change of speaker that history does not show yet.
type Handover struct {
	View      string    `db:"view"`
	Since     time.Time `db:"since"`
	Collector string    `db:"collector"`
	PeerID    string    `db:"peer_id"`
}

// Handovers lists changes of speaker older than a grace period, in which every
// server learns of them.
func (s *Store) Handovers(ctx context.Context, grace time.Duration) ([]Handover, error) {
	return collect[Handover](ctx, s, "SELECT view, since, collector, peer_id FROM speakers WHERE NOT recorded AND since < now() - $1::interval ORDER BY since LIMIT 2000", grace)
}

// HandoverDone marks a change of speaker as recorded.
func (s *Store) HandoverDone(ctx context.Context, h *Handover) error {
	return s.exec(ctx, "UPDATE speakers SET recorded = true WHERE view = $1 AND since = $2", h.View, h.Since)
}

// view identifies what a peer record watches. Two sessions with one router
// count as the same view only when they carry the same families. The name is
// the one that the router reports, so that giving it another changes no view.
func (p *Peer) view() string {
	fams := slices.Sorted(slices.Values(p.Families))
	b, _ := json.Marshal([]string{p.RouterName, p.Source, p.RIB, p.VRFRD, p.Address, strings.Join(fams, ",")}) //nolint:errchkjson // strings always encode
	return string(b)
}

const peerColumns = "collector, id, source, router, router_name, reported_name, address, asn, local_asn, bgp_id, vrf_rd, vrf_name, description, software, rib, families, addresses, location, up, since, session_id, current_table, kept_since, flaps, down_reason, synced, speaker, live_copies"

// Peers lists every known peer, but not those of collectors whose access was
// withdrawn: that they are down is no news about the network.
func (s *Store) Peers(ctx context.Context) ([]Peer, error) {
	return collect[Peer](ctx, s, "SELECT "+peerColumns+" FROM peer_views WHERE collector NOT IN (SELECT id FROM collectors WHERE revoked_at IS NOT NULL) ORDER BY collector, router_name, address, vrf_rd, rib")
}

// PeersOf lists the sessions with one router.
func (s *Store) PeersOf(ctx context.Context, router string) ([]Peer, error) {
	return collect[Peer](ctx, s, "SELECT "+peerColumns+" FROM peer_views WHERE view = ANY(ARRAY(SELECT view FROM peers WHERE router_name = $1)) AND router_name = $1 AND collector NOT IN (SELECT id FROM collectors WHERE revoked_at IS NOT NULL) ORDER BY collector, address, vrf_rd, rib", router)
}

// Router is a router with its sessions added up.
type Router struct {
	Name       string    `db:"name" json:"name"`
	Location   string    `db:"location" json:"location,omitempty"`
	Address    string    `db:"address" json:"address"`
	Collectors []string  `db:"collectors" json:"collectors"`
	Sessions   int       `db:"sessions" json:"sessions"`
	Down       int       `db:"down" json:"down" doc:"Sessions that are down"`
	Lost       int       `db:"lost" json:"lost" doc:"Those of them that no other collector covers"`
	Arriving   int       `db:"arriving" json:"arriving" doc:"Sessions whose first table still arrives, so that the number of routes is too low"`
	Resets     int64     `db:"resets" json:"resets"`
	Changed    time.Time `db:"changed" json:"changed" doc:"When one of its sessions last went up or down"`
}

// Routers adds up the sessions of every router. The answer grows with the
// number of routers, not with that of their neighbors.
func (s *Store) Routers(ctx context.Context) ([]Router, error) {
	return collect[Router](ctx, s, `SELECT router_name AS name, max(location) AS location, min(router) AS address,
		array_agg(DISTINCT collector ORDER BY collector) AS collectors, sum(n)::int AS sessions, sum(down)::int AS down,
		sum(CASE WHEN seen THEN 0 ELSE down END)::int AS lost, sum(CASE WHEN whole THEN 0 ELSE arriving END)::int AS arriving,
		sum(flaps)::bigint AS resets, max(since) AS changed
		FROM (SELECT router_name, collector, max(location) AS location, min(router) AS router, count(*) AS n, count(*) FILTER (WHERE NOT up) AS down, count(*) FILTER (WHERE up AND NOT synced) AS arriving,
		    bool_or(bool_or(up AND synced)) OVER (PARTITION BY router_name, source, rib, vrf_rd, address) AS whole,
		    sum(flaps) AS flaps, max(since) AS since, bool_or(bool_or(up)) OVER (PARTITION BY router_name, source, rib, vrf_rd, address) AS seen
		  FROM peers WHERE collector NOT IN (SELECT id FROM collectors WHERE revoked_at IS NOT NULL)
		  GROUP BY router_name, collector, source, rib, vrf_rd, address) p
		GROUP BY router_name`)
}

// SessionCount is how many sessions a collector has.
type SessionCount struct {
	Collector string `db:"collector"`
	Up        int    `db:"up"`
	Standby   int    `db:"standby"`
}

// SessionCounts counts the sessions of each collector that are up.
func (s *Store) SessionCounts(ctx context.Context) ([]SessionCount, error) {
	return collect[SessionCount](ctx, s, "SELECT collector, count(*)::int AS up, (count(*) FILTER (WHERE speaker != collector))::int AS standby FROM peer_views WHERE up GROUP BY collector")
}

// Speaker names the router behind the copy of a view that is in use.
type Speaker struct {
	Copy
	Router string `db:"router_name"`
}

// Speakers lists every copy that is in use, with its router.
func (s *Store) Speakers(ctx context.Context) ([]Speaker, error) {
	return collect[Speaker](ctx, s, "SELECT collector, id, router_name FROM peer_views WHERE speaker = collector")
}

// AddressOwner is the router that an address leads to.
type AddressOwner struct {
	Address    string `db:"address" json:"address"`
	Router     string `db:"router" json:"router"`
	NeighborAS int64  `db:"neighbor_as" json:"neighbor_as,omitempty" doc:"Set when the address belongs to a neighbor of the router in this AS, not to the router"`
}

// AddressOwners tells which routers have these addresses, or a neighbor there.
func (s *Store) AddressOwners(ctx context.Context, addresses []string) ([]AddressOwner, error) {
	return collect[AddressOwner](ctx, s, `SELECT DISTINCT ON (address) address, router, neighbor_as FROM (
		SELECT a AS address, p.router_name AS router, p.neighbor_as FROM unnest($1::text[]) a CROSS JOIN LATERAL (
			SELECT router_name, collector, 0::bigint AS neighbor_as FROM peers WHERE router = a
			UNION ALL SELECT router_name, collector, 0 FROM peers WHERE addresses @> ARRAY[a]
			UNION ALL SELECT router_name, collector, 0 FROM peers WHERE bgp_id = a AND (source = 'bgp' OR rib = 'loc-rib')
			UNION ALL SELECT router_name, collector, asn FROM peers WHERE address = a AND source = 'bmp') p
		WHERE p.collector NOT IN (SELECT id FROM collectors WHERE revoked_at IS NOT NULL)) o ORDER BY address, neighbor_as > 0, router`, addresses)
}

// PeersAt lists the peers there were at a time, with the state they had. Of
// sessions older than what is kept, the present state is all that is known.
func (s *Store) PeersAt(ctx context.Context, at time.Time) ([]Peer, error) {
	return collect[Peer](ctx, s, `SELECT `+strings.NewReplacer(", up, since,", ", was AS up, coalesce(at, since) AS since,", "kept_since", "NULL::timestamptz AS kept_since", "live_copies", "CASE WHEN was THEN 1 ELSE 0 END::bigint AS live_copies").Replace(peerColumns)+` FROM (
		  SELECT p.*, e.ts AS at, coalesce(e.up, p.up) AS was FROM peer_views p LEFT JOIN LATERAL (
		    SELECT ts, up FROM peer_events e WHERE e.collector = p.collector AND e.peer_id = p.id AND ts <= $1 ORDER BY ts DESC LIMIT 1) e ON true
		  WHERE e.ts IS NOT NULL OR p.since <= $1) p
		ORDER BY collector, router_name, address, vrf_rd, rib`, at)
}

// Place is a location and how many routers stand there.
type Place struct {
	Name    string `db:"name"`
	Routers int    `db:"routers"`
}

// FindLocations returns places whose name contains a text. Those that start
// with it come first.
func (s *Store) FindLocations(ctx context.Context, text string, limit int) ([]Place, error) {
	t := escapeLike.Replace(text)
	return collect[Place](ctx, s, `SELECT location AS name, count(DISTINCT router_name)::int AS routers FROM peers
		WHERE location != '' AND location ILIKE $1 GROUP BY location ORDER BY location ILIKE $2 DESC, location LIMIT $3`, "%"+t+"%", t+"%", limit)
}

// RouterRef names a router.
type RouterRef struct {
	Name     string `db:"name"`
	Location string `db:"location"`
}

// FindRouters returns routers whose name contains a text or whose address
// starts with it.
func (s *Store) FindRouters(ctx context.Context, text string, limit int) ([]RouterRef, error) {
	t := escapeLike.Replace(text)
	return collect[RouterRef](ctx, s, `SELECT router_name AS name, max(location) AS location FROM peers
		WHERE router_name ILIKE $1 OR router LIKE $2 GROUP BY router_name ORDER BY router_name ILIKE $2 DESC, router_name LIMIT $3`, "%"+t+"%", t+"%", limit)
}

// RoutersAt returns the addresses of the routers at a location, whatever the
// case of its name.
func (s *Store) RoutersAt(ctx context.Context, location string) ([]string, error) {
	type row struct {
		Router string `db:"router"`
	}
	rows, err := collect[row](ctx, s, "SELECT DISTINCT router FROM peers WHERE lower(location) = lower($1) ORDER BY router", location)
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Router
	}
	return out, err
}

// PeerUp records a new session. Replays of older sessions are ignored.
func (s *Store) PeerUp(ctx context.Context, p *Peer) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO peers (collector, id, source, router, router_name, reported_name, address, asn, local_asn, bgp_id, vrf_rd, rib, families, addresses, given_location, location, view, vrf_name, description, software, up, since, session_id, table_id, table_session)
			VALUES ($1, $2, $3, $4, `+named("$4", "$5")+`, $5, $6, $7, $8, $9, $10, $11, $12, coalesce($15::text[], '{}'), $16, `+placed("$16", "$4")+`, $17, $18, $19, $20, true, $13, $14, $21, $14)
			ON CONFLICT (collector, id) DO UPDATE SET router_name = excluded.router_name, reported_name = excluded.reported_name, asn = excluded.asn, local_asn = excluded.local_asn,
			  bgp_id = excluded.bgp_id, families = excluded.families, addresses = excluded.addresses, given_location = excluded.given_location, location = excluded.location, view = excluded.view, vrf_name = excluded.vrf_name, description = excluded.description, software = excluded.software, up = true, since = excluded.since, session_id = excluded.session_id,
			  down_reason = '', synced = false, leftover = peers.leftover OR peers.up OR peers.held_since IS NOT NULL,
			  table_id = excluded.table_id, table_session = excluded.table_session, held_since = NULL, withdrawn_at = NULL,
			  renew = peers.renew AND excluded.table_id != excluded.session_id
			WHERE peers.session_id < excluded.session_id`,
			p.Collector, p.ID, p.Source, p.Router, p.RouterName, p.Address, p.ASN, p.LocalASN, p.BGPID, p.VRFRD, p.RIB, p.Families, p.Since, p.SessionID, p.Addresses, p.Location, p.view(), p.VRFName, p.Description, p.Software, cmp.Or(p.TableID, p.SessionID)); err != nil {
			return wrap("record peer", err)
		}
		return peerEvent(ctx, tx, p, true, p.Since, "")
	})
}

func peerEvent(ctx context.Context, tx pgx.Tx, p *Peer, up bool, at time.Time, reason string) error {
	_, err := tx.Exec(ctx, "INSERT INTO peer_events (ts, collector, peer_id, up, reason) VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING",
		at, p.Collector, p.ID, up, reason)
	return wrap("record peer event", err)
}

// PeerDown records the end of a session. Whoever calls it queues a sweep first.
func (s *Store) PeerDown(ctx context.Context, p *Peer, at time.Time, reason string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE peers SET up = false, since = $4, flaps = flaps + 1, down_reason = $5, synced = true, leftover = false
			WHERE collector = $1 AND id = $2 AND session_id = $3 AND up`, p.Collector, p.ID, p.SessionID, at, reason); err != nil {
			return wrap("record peer down", err)
		}
		return peerEvent(ctx, tx, p, false, at, reason)
	})
}

// RemovePeers forgets sessions of a router that are down: one, or without an ID
// all of them. A session whose routes are still being withdrawn stays, because
// that needs to know whether another collector sees them. So does one whose
// routes are kept: its collector may go on with them any moment. It returns how many
// are gone. One that the router reports again comes back.
func (s *Store) RemovePeers(ctx context.Context, router, collector, id, by string) (int, error) {
	var gone []Copy
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM peers p WHERE router_name = $1 AND NOT up AND ($3 = '' OR (collector = $2 AND id = $3)) AND NOT `+kept+`
			AND NOT EXISTS (SELECT 1 FROM sweeps w WHERE w.collector = p.collector AND w.peer_id = p.id) RETURNING collector, id`, router, collector, id)
		if err != nil {
			return wrap("remove sessions", err)
		}
		if gone, err = pgx.CollectRows(rows, pgx.RowToStructByName[Copy]); err != nil || len(gone) == 0 {
			return wrap("remove sessions", err)
		}
		return closeRemoved(ctx, tx, gone, by)
	})
	return len(gone), err
}

// closeRemoved ends what is open about sessions that were removed.
func closeRemoved(ctx context.Context, tx pgx.Tx, gone []Copy, by string) error {
	b := &pgx.Batch{}
	for _, c := range gone {
		b.Queue("UPDATE anomalies SET status = 'resolved', updated_by = $3 WHERE status != 'resolved' AND kind IN ('session-down', 'session-flapping') AND collector = $1 AND peer_id = $2",
			c.Collector, c.PeerID, by)
		b.Queue("DELETE FROM held_sessions WHERE collector = $1 AND peer_id = $2", c.Collector, c.PeerID)
		b.Queue(closeSent+"about = $1 AND event->>'type' LIKE 'session.%'", c.Collector+"/"+c.PeerID)
	}
	return wrap("forget removed sessions", tx.SendBatch(ctx, b).Close())
}

// PeerSynced marks a session's initial table as complete at a time.
func (s *Store) PeerSynced(ctx context.Context, collector, id string, session int64, at time.Time) error {
	_, err := s.pool.Exec(ctx, "UPDATE peers SET synced = true, leftover = false, first_table_at = coalesce(first_table_at, $4) WHERE collector = $1 AND id = $2 AND session_id = $3", collector, id, session, at)
	return wrap("mark peer synced", err)
}

// Away is a session that ended and has not come back.
type Away struct {
	Collector string    `db:"collector"`
	PeerID    string    `db:"peer_id"`
	Router    string    `db:"router_name"`
	At        time.Time `db:"at"`
	// Since is when the server first heard, of late, that it ended.
	Since time.Time `db:"since"`
	// Due is when it was away long enough and its routes were withdrawn.
	Due time.Time `db:"due"`
}

// Away lists the sessions that are down and became due after one time and up to
// another. They are due after some wait, but not while their routes are kept or
// still being withdrawn.
func (s *Store) Away(ctx context.Context, after, until time.Time, wait time.Duration) ([]Away, error) {
	return collect[Away](ctx, s, `SELECT * FROM (SELECT p.collector, p.id AS peer_id, p.router_name, e.stored_at AS at,
		  least(e.stored_at, (SELECT min(stored_at) FROM peer_events x WHERE x.collector = p.collector AND x.peer_id = p.id AND NOT x.up AND x.stored_at > now() - interval '2 days')) AS since,
		  greatest(e.stored_at + $3::interval, p.withdrawn_at) AS due
		FROM peers p JOIN LATERAL (SELECT stored_at FROM peer_events e WHERE e.collector = p.collector AND e.peer_id = p.id AND NOT e.up ORDER BY ts DESC LIMIT 1) e ON true
		WHERE NOT p.up AND e.stored_at <= $2::timestamptz - $3::interval AND NOT `+kept+`
		  AND NOT EXISTS (SELECT 1 FROM sweeps w WHERE w.collector = p.collector AND w.peer_id = p.id AND w.family = '')) x
		WHERE due > $1 AND due <= $2 ORDER BY collector, peer_id`, after, until, wait)
}

// FirstTables returns when the tables of peers were complete for the first
// time. Those that never were are missing.
func (s *Store) FirstTables(ctx context.Context, of []Copy) (map[Copy]time.Time, error) {
	collectors, ids := make([]string, len(of)), make([]string, len(of))
	for i, c := range of {
		collectors[i], ids[i] = c.Collector, c.PeerID
	}
	rows, err := collect[struct {
		Copy
		At time.Time `db:"first_table_at"`
	}](ctx, s, `SELECT collector, id, first_table_at FROM peers
		WHERE first_table_at IS NOT NULL AND (collector, id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`, collectors, ids)
	out := map[Copy]time.Time{}
	for _, r := range rows {
		out[r.Copy] = r.At
	}
	return out, err
}

// Stale lists peers whose old routes are due for cleanup: sessions up for a
// while without a complete End-of-RIB, and sessions that a restarted collector
// did not bring back.
func (s *Store) Stale(ctx context.Context, grace time.Duration) (unsynced, orphaned []Peer, err error) {
	// A collector that has just come back may still have to say what became of
	// its peers.
	const settled = ` AND EXISTS (SELECT 1 FROM collectors c WHERE c.id = p.collector AND c.connected
		AND c.connected_at < now() - $1::interval AND c.behind_at < now() - $1::interval`
	unsynced, err = collect[Peer](ctx, s, "SELECT "+peerColumns+" FROM peer_views p WHERE up AND NOT synced AND since < now() - $1::interval"+settled+")", grace)
	if err != nil {
		return nil, nil, err
	}
	orphaned, err = collect[Peer](ctx, s, `SELECT `+peerColumns+` FROM peer_views p WHERE (up OR kept_since IS NOT NULL)`+settled+` AND p.session_id < c.boot_id)`, grace)
	return unsynced, orphaned, err
}

// Sweep asks to withdraw the routes of a peer that it announced in sessions
// before one, as of a time. An empty family covers all of them.
type Sweep struct {
	Collector string `db:"collector"`
	PeerID    string `db:"peer_id"`
	Family    string `db:"family"`
	Before    int64  `db:"before"`
	Seq       int64  `db:"seq"`
	// Covered says that another collector sees the same view, so that the
	// router still has those routes.
	Covered bool `db:"covered"`
	// LostAt is when the server first heard, of late, that a session ended.
	LostAt *time.Time `db:"lost_at"`
}

// Gone says that the router is back with a whole table, so that what is not in
// it is gone. That comes for each family, or by the clock with the start of the
// session as its time. The end of a session comes later than its start, and is
// for all families.
func (w *Sweep) Gone() bool { return w.Family != "" || w.Seq == w.Before }

// QueueSweep remembers what to withdraw. With ifLeft it does so only if there
// may be something: routes of a session that did not end in order, or a session
// that ended, whose routes may not have come back.
func (s *Store) QueueSweep(ctx context.Context, w *Sweep, ifLeft bool) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO sweeps (collector, peer_id, family, before, seq) SELECT $1, $2, $3, $4, $5
		WHERE NOT $6 OR EXISTS (SELECT 1 FROM peers WHERE collector = $1 AND id = $2 AND (leftover OR flaps > 0)) ON CONFLICT DO NOTHING`,
		w.Collector, w.PeerID, w.Family, w.Before, w.Seq, ifLeft)
	return wrap("queue sweep", err)
}

// Sweeps returns what to withdraw, oldest first.
func (s *Store) Sweeps(ctx context.Context, limit int) ([]Sweep, error) {
	return collect[Sweep](ctx, s, `WITH w AS (SELECT * FROM sweeps ORDER BY seq LIMIT $1),
		v AS (`+covering("w")+`)
		SELECT w.*, coalesce(v.covered, false) AS covered,
		  (SELECT min(stored_at) FROM peer_events e WHERE e.collector = w.collector AND e.peer_id = w.peer_id AND NOT up
		     AND (stored_at > now() - interval '2 days' OR ts = (SELECT max(ts) FROM peer_events e WHERE e.collector = w.collector AND e.peer_id = w.peer_id AND NOT up))) AS lost_at
		FROM w LEFT JOIN v ON v.collector = w.collector AND v.id = w.peer_id ORDER BY seq`, limit)
}

// SweepsDone forgets what was withdrawn.
func (s *Store) SweepsDone(ctx context.Context, ws []Sweep) error {
	b := &pgx.Batch{}
	for i := range ws {
		w := &ws[i]
		b.Queue("DELETE FROM sweeps WHERE collector = $1 AND peer_id = $2 AND family = $3 AND before = $4 AND seq = $5", w.Collector, w.PeerID, w.Family, w.Before, w.Seq)
		if w.Family == "" {
			b.Queue("UPDATE peers SET withdrawn_at = now() WHERE collector = $1 AND id = $2 AND NOT up", w.Collector, w.PeerID)
		}
	}
	return wrap("finish sweeps", s.pool.SendBatch(ctx, b).Close())
}

// PeerEvent is a session transition.
type PeerEvent struct {
	ID         int64     `db:"id" json:"id"`
	Time       time.Time `db:"ts" json:"time"`
	Collector  string    `db:"collector" json:"collector"`
	PeerID     string    `db:"peer_id" json:"peer_id"`
	RouterName string    `db:"router_name" json:"router_name"`
	Address    string    `db:"address" json:"address"`
	ASN        int64     `db:"asn" json:"asn"`
	Source     string    `db:"source" json:"source" enum:"bgp,bmp"`
	RIB        string    `db:"rib" json:"rib"`
	Up         bool      `db:"up" json:"up"`
	Reason     string    `db:"reason" json:"reason"`
}

// PeerEvents lists session transitions since a time, newest first. A text looks
// for part of a router, a neighbor, a collector or a reason. before continues
// after the event with that ID.
func (s *Store) PeerEvents(ctx context.Context, since time.Time, router, text string, before int64, limit int) ([]PeerEvent, error) {
	return collect[PeerEvent](ctx, s, `SELECT e.id, e.ts, e.collector, e.peer_id, p.router_name, p.address, p.asn, p.source, p.rib, e.up, e.reason
		FROM peer_events e JOIN peers p ON p.collector = e.collector AND p.id = e.peer_id
		WHERE e.ts >= $1 AND ($2 = '%%' OR p.router_name ILIKE $2 OR p.address ILIKE $2 OR e.collector ILIKE $2 OR e.reason ILIKE $2)
		AND ($3 = 0 OR (e.ts, e.id) < (SELECT ts, id FROM peer_events WHERE id = $3))
		AND ($5 = '' OR p.router_name = $5)
		ORDER BY e.ts DESC, e.id DESC LIMIT $4`, since, "%"+escapeLike.Replace(text)+"%", before, limit, router)
}

// Anomaly is a detected problem.
type Anomaly struct {
	ID          int64           `db:"id" json:"id"`
	Fingerprint string          `db:"fingerprint" json:"-"`
	Kind        string          `db:"kind" json:"kind"`
	Severity    string          `db:"severity" json:"severity" enum:"critical,warning,info"`
	Title       string          `db:"title" json:"title"`
	Family      string          `db:"family" json:"family,omitempty"`
	NLRI        string          `db:"nlri" json:"nlri,omitempty"`
	RD          string          `db:"rd" json:"rd,omitempty"`
	Collector   string          `db:"collector" json:"collector,omitempty"`
	PeerID      string          `db:"peer_id" json:"peer_id,omitempty"`
	Details     json.RawMessage `db:"details" json:"details"`
	Status      string          `db:"status" json:"status" enum:"open,acknowledged,resolved"`
	FirstSeen   time.Time       `db:"first_seen" json:"first_seen"`
	LastSeen    time.Time       `db:"last_seen" json:"last_seen"`
	Occurrences int64           `db:"occurrences" json:"occurrences"`
	UpdatedBy   string          `db:"updated_by" json:"updated_by,omitempty"`
	Note        string          `db:"note" json:"note,omitempty"`
}

const anomalyColumns = "id, fingerprint, kind, severity, title, family, nlri, rd, collector, peer_id, details, status, first_seen, last_seen, occurrences, updated_by, note"

// RecordAnomalies merges findings into the live records that share their
// fingerprint, in one statement, and returns how many are new.
func (s *Store) RecordAnomalies(ctx context.Context, as []Anomaly) (int, error) {
	if len(as) == 0 {
		return 0, nil
	}
	b, err := json.Marshal(toRows(as))
	if err != nil {
		return 0, wrap("encode anomalies", err)
	}
	rows, err := s.pool.Query(ctx, `INSERT INTO anomalies (fingerprint, kind, severity, title, family, nlri, rd, collector, peer_id, details, first_seen, last_seen)
		SELECT DISTINCT ON (fingerprint) fingerprint, kind, severity, title, family, nlri, rd, collector, peer_id, details, last_seen, last_seen
		FROM jsonb_to_recordset($1::jsonb) AS x(fingerprint text, kind text, severity text, title text, family text, nlri text, rd text,
		  collector text, peer_id text, details jsonb, last_seen timestamptz)
		ON CONFLICT (fingerprint) WHERE status != 'resolved' DO UPDATE SET last_seen = excluded.last_seen, title = excluded.title,
		  details = excluded.details,
		  -- While it is open it only gets worse, so that whoever was told of the start is told of the end.
		  severity = CASE WHEN array_position(ARRAY['info', 'warning', 'critical'], excluded.severity) > array_position(ARRAY['info', 'warning', 'critical'], anomalies.severity)
		    THEN excluded.severity ELSE anomalies.severity END, occurrences = anomalies.occurrences + 1
		RETURNING (xmax = 0) AS inserted`, b)
	if err != nil {
		return 0, wrap("record anomalies", err)
	}
	created := 0
	var inserted bool
	_, err = pgx.ForEachRow(rows, []any{&inserted}, func() error {
		if inserted {
			created++
		}
		return nil
	})
	return created, wrap("record anomalies", err)
}

// AnomalyKind is a switch for one kind of anomaly.
type AnomalyKind struct {
	Kind      string     `db:"kind" json:"kind"`
	Enabled   bool       `db:"enabled" json:"enabled"`
	Scope     string     `db:"scope" json:"scope" enum:",all,mine" doc:"Whose routes it looks at. Empty means what the scope for all kinds says"`
	UpdatedBy string     `db:"updated_by" json:"updated_by,omitempty"`
	UpdatedAt *time.Time `db:"updated_at" json:"updated_at,omitempty"`
}

// AnomalyKinds lists the switches that somebody touched. All others are on.
func (s *Store) AnomalyKinds(ctx context.Context) ([]AnomalyKind, error) {
	return collect[AnomalyKind](ctx, s, "SELECT kind, enabled, scope, updated_by, updated_at FROM anomaly_kinds ORDER BY kind")
}

// SetAnomalyKind turns a kind on or off. Turning it off closes what is open.
func (s *Store) SetAnomalyKind(ctx context.Context, kind string, enabled bool, by string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO anomaly_kinds (kind, enabled, updated_by) VALUES ($1, $2, $3)
			ON CONFLICT (kind) DO UPDATE SET enabled = excluded.enabled, updated_by = excluded.updated_by, updated_at = now()`, kind, enabled, by); err != nil {
			return wrap("switch anomaly kind", err)
		}
		if enabled {
			return nil
		}
		_, err := tx.Exec(ctx, "UPDATE anomalies SET status = 'resolved', updated_by = $2 WHERE kind = $1 AND status != 'resolved'", kind, by)
		return wrap("close anomalies", err)
	})
}

// anomalyRow spells out every field: the listing type omits empty strings,
// which would arrive in the database as NULL.
type anomalyRow struct {
	Fingerprint string          `json:"fingerprint"`
	Kind        string          `json:"kind"`
	Severity    string          `json:"severity"`
	Title       string          `json:"title"`
	Family      string          `json:"family"`
	NLRI        string          `json:"nlri"`
	RD          string          `json:"rd"`
	Collector   string          `json:"collector"`
	PeerID      string          `json:"peer_id"`
	Details     json.RawMessage `json:"details"`
	LastSeen    time.Time       `json:"last_seen"`
}

func toRows(as []Anomaly) []anomalyRow {
	out := make([]anomalyRow, len(as))
	for i := range as {
		a := &as[i]
		out[i] = anomalyRow{a.Fingerprint, a.Kind, a.Severity, a.Title, a.Family, a.NLRI, a.RD, a.Collector, a.PeerID, a.Details, a.LastSeen}
		if len(a.Details) == 0 {
			out[i].Details = json.RawMessage("{}")
		}
	}
	return out
}

// ResolveQuiet closes anomalies of the given kinds that have stopped
// recurring.
func (s *Store) ResolveQuiet(ctx context.Context, kinds []string, quiet time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE anomalies SET status = 'resolved', updated_by = 'system'
		WHERE status != 'resolved' AND kind = ANY($1) AND last_seen < now() - $2::interval`, kinds, quiet)
	return wrap("resolve anomalies", err)
}

// AnomalyFilter narrows a listing. Empty fields do not restrict.
type AnomalyFilter struct {
	Status, Severity, Kind, NLRI string
	Text                         string // Part of the title or the route.
	Before                       int64
	Limit                        int
}

// Anomalies lists records, newest first by ID.
func (s *Store) Anomalies(ctx context.Context, f AnomalyFilter) ([]Anomaly, error) {
	return collect[Anomaly](ctx, s, "SELECT "+anomalyColumns+` FROM anomalies
		WHERE ($1 = '' OR status = $1) AND ($2 = '' OR severity = $2) AND ($3 = '' OR kind = $3) AND ($4 = '' OR nlri = $4) AND ($5 = 0 OR id < $5)
		AND ($7 = '%%' OR title ILIKE $7 OR nlri ILIKE $7)
		ORDER BY id DESC LIMIT $6`, f.Status, f.Severity, f.Kind, f.NLRI, f.Before, f.Limit, "%"+escapeLike.Replace(f.Text)+"%")
}

// AnomalyCount is the number of open anomalies of one severity.
type AnomalyCount struct {
	Severity string `db:"severity" json:"severity"`
	Count    int64  `db:"count" json:"count"`
}

// OpenAnomalies counts open records by severity.
func (s *Store) OpenAnomalies(ctx context.Context) ([]AnomalyCount, error) {
	return collect[AnomalyCount](ctx, s, "SELECT severity, count(*) AS count FROM anomalies WHERE status = 'open' GROUP BY severity ORDER BY severity")
}

// UpdateAnomaly changes a record's status and note.
func (s *Store) UpdateAnomaly(ctx context.Context, id int64, status, note, by string) (Anomaly, error) {
	return one[Anomaly](ctx, s, "UPDATE anomalies SET status = $2, note = $3, updated_by = $4 WHERE id = $1 RETURNING "+anomalyColumns, id, status, note, by)
}

// Prune deletes operational records older than the retention period.
func (s *Store) Prune(ctx context.Context, keep time.Duration) error {
	for _, sql := range []string{
		"DELETE FROM peer_events WHERE ts < now() - $1::interval",
		"DELETE FROM alert_log WHERE ts < now() - $1::interval",
		"DELETE FROM anomalies WHERE status = 'resolved' AND last_seen < now() - $1::interval",
	} {
		if _, err := s.pool.Exec(ctx, sql, keep); err != nil {
			return wrap("prune", err)
		}
	}
	return nil
}
