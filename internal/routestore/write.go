package routestore

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

// ErrInvalidBatch marks a batch that can never be stored, so that the caller
// does not retry it forever.
var ErrInvalidBatch = errors.New("invalid batch")

// Insert stores a batch's routes. The same collector, boot and sequence is
// stored once, however often it is delivered. Routes of peers on standby, by
// ID, go to the live table only.
func (s *Store) Insert(ctx context.Context, collector string, b *pb.Batch, standby map[string]bool) error {
	var history, live []*pb.Route
	idle := []string{}
	for i, p := range b.GetPeers() {
		if standby[p.GetId()] {
			idle = append(idle, strconv.Itoa(i))
		}
	}
	for _, r := range b.GetRoutes() {
		if int(r.GetPeer()) >= len(b.GetPeers()) {
			return fmt.Errorf("%w: peer index %d", ErrInvalidBatch, r.GetPeer())
		}
		if standby[b.GetPeers()[r.GetPeer()].GetId()] {
			live = append(live, r)
		} else {
			history = append(history, r)
		}
	}
	// Repeating this one is harmless: newer rows replace equal ones.
	if err := s.insert(ctx, "rib", collector, b, live); err != nil {
		return err
	}
	return s.insert(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"insert_deduplicate": 1,
		// A retry after a change of speaker carries other rows.
		"insert_deduplication_token":                         fmt.Sprintf("%s/%d/%d/%s", collector, b.GetBootId(), b.GetSeq(), strings.Join(idle, ",")),
		"deduplicate_blocks_in_dependent_materialized_views": 1,
		// The batch must stay one block for the token to cover all of it, and
		// one batch spans at most two days.
		"max_partitions_per_insert_block": 100,
	})), "route_events", collector, b, history)
}

func (s *Store) insert(ctx context.Context, table, collector string, b *pb.Batch, routes []*pb.Route) error {
	if len(routes) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO "+table+" ("+storedColumns+")")
	if err != nil {
		return fmt.Errorf("prepare insert: %w", err)
	}
	defer func() { _ = batch.Abort() }()
	empty := &pb.Attributes{}
	for _, r := range routes {
		a := empty
		if !r.GetWithdrawn() {
			if int(r.GetAttributes()) >= len(b.GetAttributes()) {
				return fmt.Errorf("%w: attribute index %d", ErrInvalidBatch, r.GetAttributes())
			}
			a = b.GetAttributes()[r.GetAttributes()]
		}
		if err := batch.Append(row(collector, r, b.GetPeers()[r.GetPeer()], a)...); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidBatch, err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("insert routes: %w", err)
	}
	return nil
}

func row(collector string, r *pb.Route, p *pb.Peer, a *pb.Attributes) []any {
	addr := netip.IPv6Unspecified()
	if x, ok := netip.AddrFromSlice(r.GetAddr()); ok {
		addr = mapped(x)
	}
	e := r.GetEvpn()
	return []any{
		r.GetSeq(), flag(r.GetWithdrawn()), p.GetSessionId(), collector, p.GetSource(), p.GetRouter(), p.GetRouterName(),
		p.GetId(), p.GetAddress(), p.GetAsn(), p.GetDistinguisher(), p.GetRib(), r.GetFamily(), addr,
		uint8(r.GetPrefixLen()), //nolint:gosec // 0..128
		r.GetNlri(), r.GetRd(), r.GetPathId(),
		uint8(e.GetRouteType()), //nolint:gosec // one octet on the wire
		e.GetEsi(), e.GetEthernetTag(), e.GetMac(), e.GetGateway(), nonNil(r.GetLabels()),
		a.GetOrigin(), pathText(a), nonNil(a.GetAsPathAsns()),
		uint16(a.GetAsPathLength()), //nolint:gosec // bounded by message size
		a.GetOriginAs(), a.GetNextHop(), a.Med, a.LocalPref, flag(a.GetAtomicAggregate()), a.GetAggregator(),
		nonNil(a.GetCommunities()), nonNil(a.GetLargeCommunities()), nonNil(a.GetExtCommunities()), nonNil(a.GetRouteTargets()),
		a.GetOriginatorId(), nonNil(a.GetClusterList()), a.Aigp, a.GetPmsiTunnel(), a.GetPrefixSid(), a.GetEncapsulation(),
		a.GetRouterMac(), a.MacMobility, flag(a.GetMacSticky()), nonNil(a.GetOther()),
	}
}

// pathText returns the printed AS path when it says more than its numbers.
func pathText(a *pb.Attributes) string {
	b := make([]byte, 0, len(a.GetAsPath()))
	for i, n := range a.GetAsPathAsns() {
		if i > 0 {
			b = append(b, ' ')
		}
		b = strconv.AppendUint(b, uint64(n), 10)
	}
	if string(b) == a.GetAsPath() {
		return ""
	}
	return a.GetAsPath()
}

func flag(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

// Sweep withdraws a peer's routes learned in sessions older than sessionID, in
// one statement. It serves peer loss and post-resync cleanup alike. An empty
// family covers all of them. Repeating it is harmless. A peer whose view
// another collector covers is swept from the live table only: the router still
// has those routes.
func (s *Store) Sweep(ctx context.Context, collector, peerID, family string, sessionID, seq uint64, covered bool) error {
	table := "route_events"
	if covered {
		table = "rib"
	}
	q := newQuery()
	f := Filter{Collector: collector, PeerID: peerID}
	if family != "" {
		f.Families = []string{family}
	}
	key, _ := f.conditions(q)
	key = append(key, "session_id < "+q.u64(sessionID), "seq < "+q.u64(seq))
	sql := fmt.Sprintf(`INSERT INTO %s (%[2]s) SELECT * REPLACE (%[3]s AS seq, 1 AS withdrawn) FROM (SELECT %[2]s FROM rib FINAL WHERE %[4]s)`,
		table, storedColumns, q.u64(seq), where(key))
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 600, "insert_deduplicate": 0,
	}))
	if err := s.conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("sweep peer %s: %w", peerID, err)
	}
	return nil
}

// Keyframe takes a snapshot of the live table, without the views on standby.
func (s *Store) Keyframe(ctx context.Context, at time.Time, standby []View) error {
	q, cond := newQuery(), "1"
	if len(standby) > 0 {
		cond = skip(q, standby)
	}
	if err := s.snapshot(ctx, q, at, 1, cond); err != nil {
		return err
	}
	// Recorded last: readers ignore a snapshot that did not complete.
	q = newQuery()
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params))
	if err := s.conn.Exec(ctx, "INSERT INTO keyframes SELECT "+q.time(at)+", count() FROM rib FINAL"); err != nil {
		return fmt.Errorf("record keyframe: %w", err)
	}
	return nil
}

func (s *Store) snapshot(ctx context.Context, q *query, at time.Time, full uint8, cond string) error {
	taken := q.time(at)
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 3600, "insert_deduplicate": 0,
	}))
	if err := s.conn.Exec(ctx, fmt.Sprintf(`INSERT INTO route_snapshots (taken, full, %[1]s) SELECT %[2]s, %[3]d, %[1]s FROM rib FINAL WHERE %[4]s`,
		storedColumns, taken, full, cond)); err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}
	return nil
}

// Handover copies one peer's live routes into history as of a time, when that
// peer starts to speak for its view.
func (s *Store) Handover(ctx context.Context, v View, at time.Time) error {
	q := newQuery()
	return s.snapshot(ctx, q, at, 0, "collector = "+q.str(v.Collector)+" AND peer_id = "+q.str(v.PeerID))
}

// LastKeyframe returns when the newest keyframe was cut, or zero.
func (s *Store) LastKeyframe(ctx context.Context) (time.Time, error) {
	return s.lastSnapshot(ctx, time.Now())
}

// SampleCounts records the current table sizes.
func (s *Store) SampleCounts(ctx context.Context, at time.Time, standby []View) error {
	q, idle := newQuery(), "0"
	if len(standby) > 0 {
		idle = "NOT (" + skip(q, standby) + ")"
	}
	ts := q.arg("DateTime('UTC')", at.UTC().Format(time.DateTime))
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params))
	if err := s.conn.Exec(ctx, "INSERT INTO rib_counts SELECT "+ts+", collector, peer_id, family, count(), "+idle+" FROM rib FINAL GROUP BY collector, peer_id, family"); err != nil {
		return fmt.Errorf("sample table sizes: %w", err)
	}
	return nil
}

// Compact removes tombstones from the live table. Merging everything at once
// is what makes it safe: a tombstone never disappears before the older row it
// hides.
func (s *Store) Compact(ctx context.Context) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_execution_time": 3600}))
	if err := s.conn.Exec(ctx, "OPTIMIZE TABLE rib FINAL CLEANUP"); err != nil {
		return fmt.Errorf("compact live table: %w", err)
	}
	return nil
}
