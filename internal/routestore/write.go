package routestore

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

// ErrInvalidBatch marks a batch that can never be stored, so that the caller
// does not retry it forever.
var ErrInvalidBatch = errors.New("invalid batch")

// Insert stores a batch's routes. The same collector, boot and sequence is
// stored once, however often it is delivered.
func (s *Store) Insert(ctx context.Context, collector string, b *pb.Batch) error {
	if len(b.GetRoutes()) == 0 {
		return nil
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"insert_deduplicate":                                 1,
		"insert_deduplication_token":                         fmt.Sprintf("%s/%d/%d", collector, b.GetBootId(), b.GetSeq()),
		"deduplicate_blocks_in_dependent_materialized_views": 1,
		// The batch must stay one block for the token to cover all of it, and
		// one batch spans at most two days.
		"max_partitions_per_insert_block": 100,
	}))
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO route_events ("+routeColumns+")")
	if err != nil {
		return fmt.Errorf("prepare insert: %w", err)
	}
	defer func() { _ = batch.Abort() }()
	empty := &pb.Attributes{}
	for _, r := range b.GetRoutes() {
		if int(r.GetPeer()) >= len(b.GetPeers()) {
			return fmt.Errorf("%w: peer index %d", ErrInvalidBatch, r.GetPeer())
		}
		a := empty
		kind := "withdraw"
		if !r.GetWithdrawn() {
			kind = "announce"
			if int(r.GetAttributes()) >= len(b.GetAttributes()) {
				return fmt.Errorf("%w: attribute index %d", ErrInvalidBatch, r.GetAttributes())
			}
			a = b.GetAttributes()[r.GetAttributes()]
		}
		if err := batch.Append(row(collector, kind, r, b.GetPeers()[r.GetPeer()], a)...); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidBatch, err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("insert routes: %w", err)
	}
	return nil
}

func row(collector, kind string, r *pb.Route, p *pb.Peer, a *pb.Attributes) []any {
	ts := time.Unix(0, int64(r.GetSeq())).UTC() //nolint:gosec // nanoseconds fit until 2262
	addr := netip.IPv6Unspecified()
	if x, ok := netip.AddrFromSlice(r.GetAddr()); ok {
		addr = mapped(x)
	}
	e := r.GetEvpn()
	return []any{
		ts, r.GetSeq(), kind, flag(r.GetWithdrawn()), ts, p.GetSessionId(), collector, p.GetSource(), p.GetRouter(), p.GetRouterName(),
		p.GetId(), p.GetAddress(), p.GetAsn(), p.GetDistinguisher(), p.GetRib(), r.GetFamily(), addr,
		uint8(r.GetPrefixLen()), //nolint:gosec // 0..128
		r.GetNlri(), r.GetRd(), r.GetPathId(),
		uint8(e.GetRouteType()), //nolint:gosec // one octet on the wire
		e.GetEsi(), e.GetEthernetTag(), e.GetMac(), e.GetGateway(), nonNil(r.GetLabels()),
		a.GetOrigin(), a.GetAsPath(), nonNil(a.GetAsPathAsns()),
		uint16(a.GetAsPathLength()), //nolint:gosec // bounded by message size
		a.GetOriginAs(), a.GetNextHop(), a.Med, a.LocalPref, flag(a.GetAtomicAggregate()), a.GetAggregator(),
		nonNil(a.GetCommunities()), nonNil(a.GetLargeCommunities()), nonNil(a.GetExtCommunities()), nonNil(a.GetRouteTargets()),
		a.GetOriginatorId(), nonNil(a.GetClusterList()), a.Aigp, a.GetPmsiTunnel(), a.GetPrefixSid(), a.GetEncapsulation(),
		a.GetRouterMac(), a.MacMobility, flag(a.GetMacSticky()), nonNil(a.GetOther()), a.GetHash(),
	}
}

func flag(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

// Sweep withdraws a peer's routes learned in sessions older than sessionID, in
// one statement. It serves peer loss and post-resync cleanup alike. An empty
// family covers all of them. Repeating it is harmless.
func (s *Store) Sweep(ctx context.Context, collector, peerID, family string, sessionID, seq uint64) error {
	q := newQuery()
	f := Filter{Collector: collector, PeerID: peerID}
	if family != "" {
		f.Families = []string{family}
	}
	key, _ := f.conditions(q)
	key = append(key, "session_id < "+q.u64(sessionID), "seq < "+q.u64(seq))
	ts := q.time(time.Unix(0, int64(seq))) //nolint:gosec // nanoseconds fit until 2262
	sql := fmt.Sprintf(`INSERT INTO route_events (%s)
	SELECT * REPLACE (%s AS ts, %s AS seq, 'withdraw' AS kind, 1 AS withdrawn, %s AS changed_at)
	FROM (SELECT %s FROM rib FINAL WHERE %s)`, routeColumns, ts, q.u64(seq), ts, routeColumns, where(key))
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 600, "insert_deduplicate": 0,
	}))
	if err := s.conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("sweep peer %s: %w", peerID, err)
	}
	return nil
}

// Keyframe copies the live table into history.
func (s *Store) Keyframe(ctx context.Context, at time.Time) error {
	q := newQuery()
	ts := q.time(at)
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 3600, "insert_deduplicate": 0,
	}))
	if err := s.conn.Exec(ctx, fmt.Sprintf(`INSERT INTO route_events (%s)
	SELECT * REPLACE (%s AS ts, 'keyframe' AS kind) FROM (SELECT %s FROM rib FINAL)`, routeColumns, ts, routeColumns)); err != nil {
		return fmt.Errorf("write keyframe: %w", err)
	}
	// Recorded last: readers ignore a keyframe that did not complete.
	if err := s.conn.Exec(ctx, "INSERT INTO keyframes SELECT "+ts+", count() FROM rib FINAL"); err != nil {
		return fmt.Errorf("record keyframe: %w", err)
	}
	return nil
}

// LastKeyframe returns when the newest keyframe was cut, or zero.
func (s *Store) LastKeyframe(ctx context.Context) (time.Time, error) {
	t, err := s.windowStart(ctx, time.Now())
	if err != nil || t.Unix() <= 0 {
		return time.Time{}, err
	}
	return t.Add(keyframeMargin), nil
}

// SampleCounts records the current table sizes.
func (s *Store) SampleCounts(ctx context.Context, at time.Time) error {
	q := newQuery()
	ts := q.arg("DateTime('UTC')", at.UTC().Format(time.DateTime))
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params))
	if err := s.conn.Exec(ctx, "INSERT INTO rib_counts SELECT "+ts+", collector, peer_id, family, count() FROM rib FINAL GROUP BY collector, peer_id, family"); err != nil {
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
