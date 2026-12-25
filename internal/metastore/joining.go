package metastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
)

// CollectorSettings is what an administrator decides for a collector that
// joined with its own key.
type CollectorSettings struct {
	ID          string   `db:"id" json:"id"`
	Location    string   `db:"location" json:"location"`
	ASN         int64    `db:"asn" json:"asn" doc:"0 speaks no BGP"`
	RouterID    string   `db:"router_id" json:"router_id"`
	Listen      []string `db:"listen" json:"listen" doc:"Addresses that it listens on. Empty means all of them"`
	BGPPort     int      `db:"bgp_port" json:"bgp_port"`
	BMPPort     int      `db:"bmp_port" json:"bmp_port" doc:"0 takes no BMP"`
	MaxPrefixes int      `db:"max_prefixes" json:"max_prefixes" doc:"Of one router, 0 for the default"`
}

// Joining is how collectors may ask to join.
type Joining struct {
	Enabled bool     `db:"enabled" json:"enabled" doc:"Whether a collector without a code may ask"`
	Ranges  []string `db:"ranges" json:"ranges" doc:"Where they may ask from. Empty means anywhere"`
	Address string   `db:"address" json:"address" doc:"Where collectors reach this server, with the port"`
	Key     []byte   `db:"key" json:"-"`
	// Fingerprint is that of the server's own key.
	Fingerprint string `db:"fingerprint" json:"fingerprint"`
}

// CollectorKey is a collector's key and what became of it.
type CollectorKey struct {
	Fingerprint string    `db:"fingerprint" json:"fingerprint"`
	State       string    `db:"state" json:"state" enum:"waiting,refused"`
	Collector   *string   `db:"collector" json:"-"`
	Name        string    `db:"name" json:"name" doc:"What it asks to be called"`
	Location    string    `db:"location" json:"location"`
	Version     string    `db:"version" json:"version"`
	RemoteAddr  string    `db:"remote_addr" json:"remote_address"`
	FirstSeen   time.Time `db:"first_seen" json:"first_seen"`
	LastSeen    time.Time `db:"last_seen" json:"last_seen"`
}

// CollectorCode is a code that accepts one collector, without the code itself.
type CollectorCode struct {
	ID        int64             `db:"id" json:"id"`
	Settings  CollectorSettings `db:"settings" json:"settings"`
	Replace   bool              `db:"replace" json:"replace"`
	CreatedBy string            `db:"created_by" json:"created_by"`
	CreatedAt time.Time         `db:"created_at" json:"created_at"`
	ExpiresAt time.Time         `db:"expires_at" json:"expires_at"`
}

const (
	lockJoining int64 = 0x62677078_0005

	maxWaiting        = 200
	maxWaitingFromOne = 20
	// A collector that waits asks again every few seconds.
	forgetWaiting = "1 hour"
	forgetRefused = "30 days"
	joinColumns   = "fingerprint, state, collector, name, location, version, remote_addr, first_seen, last_seen"
)

// Errors of joining.
var (
	ErrRevoked = errors.New("access was revoked")
	ErrClosed  = errors.New("no requests are taken")
	ErrTooMany = errors.New("too many collectors wait")
)

// Joining returns how collectors may ask to join.
func (s *Store) Joining(ctx context.Context) (Joining, error) {
	return one[Joining](ctx, s, "SELECT enabled, ranges, address, key, fingerprint FROM collector_joining")
}

// SetJoining changes it, but not the server's key.
func (s *Store) SetJoining(ctx context.Context, j *Joining) error {
	return s.exec(ctx, "UPDATE collector_joining SET enabled = $1, ranges = $2, address = $3", j.Enabled, j.Ranges, j.Address)
}

// ServerKey stores a sealed key, unless there is one. Servers that start
// together must end up with the same.
func (s *Store) ServerKey(ctx context.Context, sealed []byte, fingerprint string) (Joining, error) {
	if _, err := s.pool.Exec(ctx, "UPDATE collector_joining SET key = $1, fingerprint = $2 WHERE key IS NULL", sealed, fingerprint); err != nil {
		return Joining{}, wrap("store the server's key", err)
	}
	return s.Joining(ctx)
}

// CollectorOf returns the collector that a key belongs to. ErrNotFound means
// that nobody accepted the key, ErrRevoked that its access was withdrawn.
func (s *Store) CollectorOf(ctx context.Context, fingerprint string) (string, error) {
	type row struct {
		ID      string `db:"id"`
		Revoked bool   `db:"revoked"`
	}
	r, err := one[row](ctx, s, `SELECT c.id, c.revoked_at IS NOT NULL AS revoked FROM collector_keys k JOIN collectors c ON c.id = k.collector WHERE k.fingerprint = $1`, fingerprint)
	if err == nil && r.Revoked {
		err = ErrRevoked
	}
	return r.ID, err
}

// Admitted reports whether a collector may deliver. An empty fingerprint means
// that it has a certificate. Once a collector has a key, only that one counts.
func (s *Store) Admitted(ctx context.Context, id, fingerprint string) (bool, error) {
	type row struct {
		OK bool `db:"ok"`
	}
	r, err := one[row](ctx, s, `SELECT NOT EXISTS (SELECT 1 FROM collectors WHERE id = $1 AND revoked_at IS NOT NULL)
		AND CASE WHEN $2::text = '' THEN NOT EXISTS (SELECT 1 FROM collector_keys WHERE collector = $1)
		         ELSE EXISTS (SELECT 1 FROM collector_keys WHERE collector = $1 AND fingerprint = $2) END AS ok`, id, fingerprint)
	return r.OK, err
}

// AskToJoin records that a collector would like to join, or lets it in if its
// code is good. hash is empty without a code. It returns the name of an accepted
// collector, and otherwise whether an administrator refused the key before.
func (s *Store) AskToJoin(ctx context.Context, k *CollectorKey, hash []byte) (id string, refused bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockJoining); err != nil {
			return wrap("lock joining", err)
		}
		if len(hash) > 0 {
			var c CollectorCode
			var settings []byte
			err := tx.QueryRow(ctx, "DELETE FROM collector_codes WHERE hash = $1 AND expires_at > now() RETURNING settings, replace", hash).Scan(&settings, &c.Replace)
			if err == nil {
				if err := json.Unmarshal(settings, &c.Settings); err != nil {
					return fmt.Errorf("read code: %w", err)
				}
				id = c.Settings.ID
				if err := insertKey(ctx, tx, k); err != nil {
					return err
				}
				return acceptKey(ctx, tx, k.Fingerprint, &c.Settings, c.Replace)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return wrap("use code", err)
			}
		}
		// Asking again must not wake up every page each time.
		tag, err := tx.Exec(ctx, `UPDATE collector_keys SET last_seen = now(), remote_addr = $2, name = $3, location = $4, version = $5
			WHERE fingerprint = $1 AND (last_seen < now() - interval '20 seconds' OR (name, location, version) IS DISTINCT FROM ($3, $4, $5))`,
			k.Fingerprint, k.RemoteAddr, k.Name, k.Location, k.Version)
		if err != nil {
			return wrap("record request", err)
		}
		if tag.RowsAffected() > 0 {
			return wrap("find request", tx.QueryRow(ctx, "SELECT state = 'refused' FROM collector_keys WHERE fingerprint = $1", k.Fingerprint).Scan(&refused))
		}
		err = tx.QueryRow(ctx, "SELECT state = 'refused' FROM collector_keys WHERE fingerprint = $1", k.Fingerprint).Scan(&refused)
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return wrap("find request", err)
		}
		return s.firstRequest(ctx, tx, k)
	})
	return id, refused, err
}

func (s *Store) firstRequest(ctx context.Context, tx pgx.Tx, k *CollectorKey) error {
	var enabled bool
	var ranges []string
	if err := tx.QueryRow(ctx, "SELECT enabled, ranges FROM collector_joining").Scan(&enabled, &ranges); err != nil {
		return wrap("find rules", err)
	}
	from, err := netip.ParseAddrPort(k.RemoteAddr)
	if !enabled || err != nil || !within(ranges, from.Addr().Unmap()) {
		return ErrClosed
	}
	if _, err := tx.Exec(ctx, `DELETE FROM collector_keys WHERE (state = 'waiting' AND last_seen < now() - $1::interval) OR (state = 'refused' AND last_seen < now() - $2::interval)`,
		forgetWaiting, forgetRefused); err != nil {
		return wrap("forget requests", err)
	}
	var all, alike int
	if err := tx.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE network = $1) FROM collector_keys WHERE state != 'accepted'", network(k.RemoteAddr)).Scan(&all, &alike); err != nil {
		return wrap("count requests", err)
	}
	if all >= maxWaiting || alike >= maxWaitingFromOne {
		return ErrTooMany
	}
	return insertKey(ctx, tx, k)
}

// network is what requests are counted by. Whoever has one IPv6 address has all
// of the /64 around it.
func network(remote string) string {
	from, err := netip.ParseAddrPort(remote)
	if err != nil {
		return remote
	}
	a := from.Addr().Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

func within(ranges []string, a netip.Addr) bool {
	for _, r := range ranges {
		if p, err := netip.ParsePrefix(r); err == nil && p.Contains(a.WithZone("")) {
			return true
		}
	}
	return len(ranges) == 0
}

func insertKey(ctx context.Context, tx pgx.Tx, k *CollectorKey) error {
	_, err := tx.Exec(ctx, `INSERT INTO collector_keys (fingerprint, state, name, location, version, remote_addr, network) VALUES ($1, 'waiting', $2, $3, $4, $5, $6)
		ON CONFLICT (fingerprint) DO UPDATE SET last_seen = now(), remote_addr = excluded.remote_addr`, k.Fingerprint, k.Name, k.Location, k.Version, k.RemoteAddr, network(k.RemoteAddr))
	return wrap("record request", err)
}

// AcceptCollector lets a key in under a name. If there is such a collector, it
// has to be replaced on purpose: only the new key counts from then on.
func (s *Store) AcceptCollector(ctx context.Context, fingerprint string, c *CollectorSettings, replace bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockJoining); err != nil {
			return wrap("lock joining", err)
		}
		return acceptKey(ctx, tx, fingerprint, c, replace)
	})
}

func acceptKey(ctx context.Context, tx pgx.Tx, fingerprint string, c *CollectorSettings, replace bool) error {
	var taken bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM collectors WHERE id = $1)", c.ID).Scan(&taken); err != nil {
		return wrap("find collector", err)
	}
	if taken && !replace {
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, "DELETE FROM collector_keys WHERE collector = $1 AND fingerprint != $2", c.ID, fingerprint); err != nil {
		return wrap("replace key", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO collectors (id, boot_id, connected, joined, location, asn, router_id, listen, bgp_port, bmp_port, max_prefixes)
		VALUES ($1, 0, false, true, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (id) DO UPDATE SET joined = true, location = excluded.location, asn = excluded.asn, router_id = excluded.router_id, listen = excluded.listen,
		  bgp_port = excluded.bgp_port, bmp_port = excluded.bmp_port, max_prefixes = excluded.max_prefixes, settings_at = clock_timestamp(), revoked_at = NULL, refused = ''`,
		c.ID, c.Location, c.ASN, c.RouterID, c.Listen, c.BGPPort, c.BMPPort, c.MaxPrefixes); err != nil {
		return wrap("add collector", err)
	}
	tag, err := tx.Exec(ctx, "UPDATE collector_keys SET state = 'accepted', collector = $2 WHERE fingerprint = $1 AND state != 'accepted'", fingerprint, c.ID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return wrap("accept key", err)
}

// CollectorRequests lists who asks to join, and who was refused.
func (s *Store) CollectorRequests(ctx context.Context) ([]CollectorKey, error) {
	return collect[CollectorKey](ctx, s, "SELECT "+joinColumns+` FROM collector_keys WHERE state = 'refused' OR (state = 'waiting' AND last_seen > now() - $1::interval)
		ORDER BY state DESC, first_seen, fingerprint`, forgetWaiting)
}

// RefuseCollector turns a request down for good.
func (s *Store) RefuseCollector(ctx context.Context, fingerprint string) error {
	return s.exec(ctx, "UPDATE collector_keys SET state = 'refused' WHERE fingerprint = $1 AND state != 'accepted'", fingerprint)
}

// AddCollectorCode stores the hash of a code and what it is good for.
func (s *Store) AddCollectorCode(ctx context.Context, hash []byte, c *CollectorCode) error {
	b, err := json.Marshal(c.Settings)
	if err != nil {
		return fmt.Errorf("encode settings: %w", err)
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockJoining); err != nil {
			return wrap("lock joining", err)
		}
		var taken bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM collectors WHERE id = $1)", c.Settings.ID).Scan(&taken); err != nil {
			return wrap("find collector", err)
		}
		if taken && !c.Replace {
			return ErrConflict
		}
		// A new code for a name replaces the one before it.
		if _, err := tx.Exec(ctx, "DELETE FROM collector_codes WHERE expires_at < now() OR settings->>'id' = $1", c.Settings.ID); err != nil {
			return wrap("forget codes", err)
		}
		_, err := tx.Exec(ctx, "INSERT INTO collector_codes (hash, settings, replace, created_by, expires_at) VALUES ($1, $2, $3, $4, $5)", hash, b, c.Replace, c.CreatedBy, c.ExpiresAt)
		return wrap("store code", err)
	})
}

// CollectorCodes lists the codes that still work.
func (s *Store) CollectorCodes(ctx context.Context) ([]CollectorCode, error) {
	return collect[CollectorCode](ctx, s, "SELECT id, settings, replace, created_by, created_at, expires_at FROM collector_codes WHERE expires_at > now() ORDER BY id")
}

// DeleteCollectorCode makes a code useless.
func (s *Store) DeleteCollectorCode(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM collector_codes WHERE id = $1", id)
}

// SettingsOf returns the settings of a collector that joined, and when they
// changed. ErrNotFound means that it has a file of its own.
func (s *Store) SettingsOf(ctx context.Context, id string) (CollectorSettings, time.Time, error) {
	type row struct {
		CollectorSettings
		At time.Time `db:"settings_at"`
	}
	r, err := one[row](ctx, s, "SELECT id, location, asn, router_id, listen, bgp_port, bmp_port, max_prefixes, settings_at FROM collectors WHERE id = $1 AND joined", id)
	return r.CollectorSettings, r.At, err
}

// SaveSettings changes them.
func (s *Store) SaveSettings(ctx context.Context, c *CollectorSettings) error {
	return s.exec(ctx, `UPDATE collectors SET location = $2, asn = $3, router_id = $4, listen = $5, bgp_port = $6, bmp_port = $7, max_prefixes = $8,
		settings_at = clock_timestamp() WHERE id = $1 AND joined`, c.ID, c.Location, c.ASN, c.RouterID, c.Listen, c.BGPPort, c.BMPPort, c.MaxPrefixes)
}

// RevokeCollector withdraws a collector's access, whatever it identifies itself
// with. What it said about routes goes too: nobody vouches for it any more.
func (s *Store) RevokeCollector(ctx context.Context, id string) error {
	if err := s.exec(ctx, "UPDATE collectors SET revoked_at = now(), connected = false WHERE id = $1 AND revoked_at IS NULL", id); err != nil {
		return err
	}
	return s.Disown(ctx, id, "the collector's access was revoked")
}

// RestoreCollector gives it back.
func (s *Store) RestoreCollector(ctx context.Context, id string) error {
	return s.exec(ctx, "UPDATE collectors SET revoked_at = NULL WHERE id = $1 AND revoked_at IS NOT NULL", id)
}

// Disown ends the sessions of a collector and withdraws its routes.
func (s *Store) Disown(ctx context.Context, id, reason string) error {
	now := time.Now()
	ps, err := collect[Peer](ctx, s, "SELECT "+peerColumns+" FROM peer_views p WHERE collector = $1", id)
	if err != nil {
		return err
	}
	for i := range ps {
		p := &ps[i]
		if !p.Up && p.Synced {
			continue
		}
		if err := s.QueueSweep(ctx, &Sweep{Collector: id, PeerID: p.ID, Before: p.SessionID + 1, Seq: now.UnixNano()}, false); err != nil {
			return err
		}
		if p.Up {
			if err := s.PeerDown(ctx, p, now, reason); err != nil {
				return err
			}
		}
	}
	return s.Elect(ctx)
}

// DisownRevoked does so only for one whose access was withdrawn.
func (s *Store) DisownRevoked(ctx context.Context, id string) error {
	if err := s.exec(ctx, "SELECT 1 FROM collectors WHERE id = $1 AND revoked_at IS NOT NULL", id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	return s.Disown(ctx, id, "the collector's access was revoked")
}
