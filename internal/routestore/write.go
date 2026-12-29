package routestore

import (
	"cmp"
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
		r.GetSeq(), flag(r.GetWithdrawn()), cmp.Or(p.GetTableId(), p.GetSessionId()), collector, p.GetSource(), p.GetRouter(), p.GetRouterName(),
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

// Sweep is a request to withdraw what a peer announced in sessions before one,
// as of a time. An empty family covers all of them.
type Sweep struct {
	Collector, PeerID, Family string
	Before, Seq               uint64
	// Gone says that the router is back without them. Otherwise nobody knows.
	Gone bool
}

// Sweep withdraws routes in one statement, which reads the live table once for
// all requests. It serves peer loss and post-resync cleanup alike. Repeating it
// is harmless. Peers whose view another collector covers are swept from the
// live table only: the router still has those routes.
func (s *Store) Sweep(ctx context.Context, ws []Sweep, covered bool) error {
	if len(ws) == 0 {
		return nil
	}
	// The time of each block rather than of the statement, which may take long:
	// followers must not have passed it already.
	table, extra, when := "route_events", "inserted_at, ", "toDateTime64(nowInBlock('UTC') + 1, 6, 'UTC'), "
	if covered {
		table, extra, when = "rib", "", ""
	}
	q := newQuery()
	todo, peers := make([]string, len(ws)), make([]string, len(ws))
	for i, w := range ws {
		todo[i] = fmt.Sprintf("(%s, %s, (%s, %d, %d, %d))", literal(w.Collector), literal(w.PeerID), literal(w.Family), w.Before, w.Seq, flag(w.Gone))
		peers[i] = fmt.Sprintf("(%s, %s)", literal(w.Collector), literal(w.PeerID))
	}
	sql := fmt.Sprintf(`INSERT INTO %[1]s (%[2]s%[4]s) SELECT %[3]s* EXCEPT (c, p, todo, due) REPLACE (due.3 AS seq, 1 AS withdrawn, if(due.4 = 1, 0, session_id) AS session_id) FROM (
		SELECT *, arrayFirst(x -> (x.1 = '' OR x.1 = family) AND session_id < x.2 AND seq < x.3, todo) AS due
		FROM (SELECT %[4]s, toString(collector) AS c, toString(peer_id) AS p FROM rib FINAL WHERE (collector, peer_id) IN (%[6]s)) AS r
		INNER JOIN (SELECT w.1 AS c, w.2 AS p, arraySort(x -> x.3, groupArray(w.3)) AS todo
		  FROM (SELECT arrayJoin(%[5]s) AS w) GROUP BY c, p) AS s USING (c, p)
	) WHERE due.3 > 0`, table, extra, when, storedColumns,
		q.arg("Array(Tuple(String, String, Tuple(String, UInt64, UInt64, UInt8)))", raw("["+strings.Join(todo, ",")+"]")),
		"SELECT arrayJoin("+q.arg("Array(Tuple(String, String))", raw("["+strings.Join(peers, ",")+"]"))+") AS w")
	return s.sweep(ctx, q, sql)
}

func (s *Store) sweep(ctx context.Context, q *query, sql string) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 600, "insert_deduplicate": 0,
	}))
	if err := s.conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("sweep: %w", err)
	}
	return nil
}

// Purge withdraws every route of a collector. Those of covered peers, which
// another collector sees as well, go from the live table only. The withdrawal
// beats whatever the collector sent, also with a time that is ahead.
func (s *Store) Purge(ctx context.Context, collector string, covered []string, asked time.Time) error {
	ids := make([]string, len(covered))
	for i, c := range covered {
		ids[i] = literal(c)
	}
	for _, x := range []struct{ table, extra, when, which string }{
		{"route_events", "inserted_at, ", "toDateTime64(nowInBlock('UTC') + 1, 6, 'UTC'), ", "NOT IN"},
		{"rib", "", "", "IN"},
	} {
		if x.table == "rib" && len(covered) == 0 {
			continue
		}
		q := newQuery()
		sql := fmt.Sprintf("INSERT INTO %s (%s%s) SELECT %s* REPLACE (greatest(seq + 1, %s) AS seq, 1 AS withdrawn) FROM (SELECT %s FROM rib FINAL WHERE collector = %s AND peer_id %s (%s))",
			x.table, x.extra, storedColumns, x.when, q.arg("UInt64", uint64(asked.UnixNano())), storedColumns, q.arg("String", collector), x.which,
			"SELECT arrayJoin("+q.arg("Array(String)", raw("["+strings.Join(ids, ",")+"]"))+")")
		if err := s.conn.Exec(clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
			"max_execution_time": 600, "insert_deduplicate": 0,
		})), sql); err != nil {
			return fmt.Errorf("withdraw all routes of a collector: %w", err)
		}
	}
	q := newQuery()
	sql := "INSERT INTO table_sizes (collector, peer_id, family, routes, seq) SELECT DISTINCT collector, peer_id, '', 0, " +
		q.u64(uint64(time.Now().UnixNano())) + " FROM table_sizes WHERE collector = " + q.str(collector)
	if err := s.conn.Exec(clickhouse.Context(ctx, clickhouse.WithParameters(q.params)), sql); err != nil {
		return fmt.Errorf("close table sizes of a collector: %w", err)
	}
	return nil
}

// raw is the value of an array parameter, which the server does not unescape as
// a whole.
type raw string

// literal quotes a text inside the value of an array parameter.
func literal(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}

// lasting is for work on the whole live table. With a billion routes that takes
// an hour or more. The context of the caller limits it. It uses few threads, so
// that people who look something up go first.
func lasting(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_execution_time": 0, "max_threads": 4, "insert_deduplicate": 0}))
}

// Keyframe takes a snapshot of the live table, without the views on standby. One
// statement sees the table at one moment, however long it takes to copy it.
func (s *Store) Keyframe(ctx context.Context, at time.Time, standby []View) error {
	if err := s.dropUnfinished(ctx); err != nil {
		return err
	}
	q, cond := newQuery(), "1"
	if len(standby) > 0 {
		cond = skip(q, standby)
	}
	taken := q.time(at)
	if err := s.conn.Exec(clickhouse.Context(lasting(ctx), clickhouse.WithParameters(q.params)), fmt.Sprintf(
		"INSERT INTO route_snapshots (taken, full, %[1]s) SELECT %[2]s, 1, %[1]s FROM rib FINAL WHERE %[3]s", storedColumns, taken, cond)); err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}
	// Recorded last: readers ignore a snapshot that did not complete.
	q = newQuery()
	taken = q.time(at)
	if err := s.conn.Exec(clickhouse.Context(lasting(ctx), clickhouse.WithParameters(q.params)),
		"INSERT INTO keyframes SELECT "+taken+", count() FROM route_snapshots WHERE full = 1 AND taken = "+taken); err != nil {
		return fmt.Errorf("record keyframe: %w", err)
	}
	return nil
}

// dropUnfinished removes what attempts left that did not complete. One day has
// one full snapshot.
func (s *Store) dropUnfinished(ctx context.Context) error {
	left, err := fetch[struct {
		ID string `ch:"partition_id"`
	}](ctx, s, `SELECT DISTINCT partition_id FROM system.parts WHERE active AND database = currentDatabase() AND table = 'route_snapshots'
		AND partition_id LIKE '1-%' AND partition_id NOT IN (SELECT concat('1-', toString(toYYYYMMDD(ts))) FROM keyframes)`, newQuery())
	if err != nil {
		return err
	}
	for _, p := range left {
		if err := s.dropPartition(ctx, "route_snapshots", "ID '"+p.ID+"'"); err != nil {
			return fmt.Errorf("drop unfinished snapshot: %w", err)
		}
	}
	return nil
}

// Takeover says from when on a collector's copy of a view is the one to record.
type Takeover struct {
	View
	Since time.Time
}

// Handover copies the live routes of peers into history, as of when they
// started to speak for their view. It can be repeated.
func (s *Store) Handover(ctx context.Context, ts []Takeover) error {
	if len(ts) == 0 {
		return nil
	}
	q := newQuery()
	list := make([]string, len(ts))
	for i, t := range ts {
		list[i] = fmt.Sprintf("('%s', %s, %s)", t.Since.UTC().Format("2006-01-02 15:04:05.000000"), literal(t.Collector), literal(t.PeerID))
	}
	of := "SELECT arrayJoin(" + q.arg("Array(Tuple(DateTime64(6, 'UTC'), String, String))", raw("["+strings.Join(list, ",")+"]")) + ") AS w"
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params), clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": 3600, "insert_deduplicate": 0,
	}))
	for _, sql := range []string{
		// What an earlier attempt left.
		"DELETE FROM route_snapshots WHERE full = 0 AND (taken, collector, peer_id) IN (" + of + ")",
		"INSERT INTO takeovers (ts, copied, collector, peer_id) SELECT w.1, now64(6) - INTERVAL 1 SECOND, w.2, w.3 FROM (" + of + ") WHERE w NOT IN (SELECT ts, collector, peer_id FROM takeovers)",
		fmt.Sprintf(`INSERT INTO route_snapshots (taken, full, %[1]s) SELECT o.ts, 0, r.* EXCEPT (c, p)
			FROM (SELECT %[1]s, toString(collector) AS c, toString(peer_id) AS p FROM rib FINAL WHERE (collector, peer_id) IN (SELECT w.2, w.3 FROM (%[2]s))) AS r
			INNER JOIN (SELECT w.1 AS ts, w.2 AS c, w.3 AS p FROM (%[2]s)) AS o ON o.c = r.c AND o.p = r.p`, storedColumns, of),
	} {
		if err := s.conn.Exec(ctx, sql); err != nil {
			return fmt.Errorf("record change of collector: %w", err)
		}
	}
	return nil
}

// LastKeyframe returns when the newest keyframe was cut, or zero.
func (s *Store) LastKeyframe(ctx context.Context) (time.Time, error) {
	return s.lastSnapshot(ctx, time.Now())
}

// Size is how many routes a peer has in one family.
type Size struct {
	PeerID, Family string
	Routes         uint64
}

// SaveSizes stores how large the tables of some peers were at a time. For these
// peers nothing from before counts any more, whenever it arrives. One without a
// family has no routes in those that are not listed.
func (s *Store) SaveSizes(ctx context.Context, collector string, seq uint64, sizes []Size) error {
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO table_sizes (collector, peer_id, family, routes, seq)")
	if err != nil {
		return fmt.Errorf("prepare table sizes: %w", err)
	}
	defer func() { _ = batch.Abort() }()
	for _, x := range sizes {
		if err := batch.Append(collector, x.PeerID, x.Family, x.Routes, seq); err != nil {
			return fmt.Errorf("store table sizes: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("store table sizes: %w", err)
	}
	return nil
}

// RouterCount is something that a router counted itself about one of its tables.
type RouterCount struct {
	Collector string    `ch:"collector" json:"-"`
	PeerID    string    `ch:"peer_id" json:"-"`
	At        time.Time `ch:"at" json:"-"`
	Kind      string    `ch:"kind" json:"kind" enum:"table,used,rejected,as-loop,originator-loop,cluster-loop,confederation-loop" doc:"table: routes in this table. used: routes of the neighbor in the routing table. The others: updates or prefixes that the router dropped, and why"`
	Family    string    `ch:"family" json:"family,omitempty" doc:"Empty for all together"`
	Value     uint64    `ch:"value" json:"value"`
	Held      *uint64   `ch:"held" json:"held,omitempty" doc:"For a table: how many routes the collector had when the router counted. Missing if the two cannot be compared"`
}

// SaveRouterCounts stores what routers counted, as told at a time.
func (s *Store) SaveRouterCounts(ctx context.Context, collector string, seq uint64, counts []RouterCount) error {
	if len(counts) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, "INSERT INTO router_counts (collector, peer_id, kind, family, value, held, seq)")
	if err != nil {
		return fmt.Errorf("prepare router counts: %w", err)
	}
	defer func() { _ = batch.Abort() }()
	for _, x := range counts {
		if err := batch.Append(collector, x.PeerID, x.Kind, x.Family, x.Value, x.Held, seq); err != nil {
			return fmt.Errorf("store router counts: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("store router counts: %w", err)
	}
	return nil
}

// RouterCounts returns what routers last counted for these views.
func (s *Store) RouterCounts(ctx context.Context, of []View) ([]RouterCount, error) {
	if len(of) == 0 {
		return nil, nil
	}
	q := newQuery()
	return fetch[RouterCount](ctx, s, `SELECT collector, peer_id, kind, family, value, held, fromUnixTimestamp64Nano(toInt64(seq), 'UTC') AS at
		FROM (SELECT *, max(seq) OVER (PARTITION BY collector, peer_id) AS newest FROM router_counts FINAL WHERE `+among(q, of)+`)
		WHERE seq = newest ORDER BY collector, peer_id, kind, family`, q)
}

// newestSizes picks the last report about each peer. A family that is not in it
// has ended.
const newestSizes = "routes > 0 AND (collector, peer_id, seq) IN (SELECT collector, peer_id, max(seq) FROM table_sizes GROUP BY collector, peer_id)"

// SampleCounts records the current table sizes, as collectors report them.
func (s *Store) SampleCounts(ctx context.Context, at time.Time, standby []View) error {
	q, idle := newQuery(), "0"
	if len(standby) > 0 {
		idle = "NOT (" + skip(q, standby) + ")"
	}
	ts := q.arg("DateTime('UTC')", at.UTC().Format(time.DateTime))
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(q.params))
	if err := s.conn.Exec(ctx, "INSERT INTO rib_counts SELECT "+ts+", collector, peer_id, family, routes, "+idle+" FROM table_sizes FINAL WHERE "+newestSizes); err != nil {
		return fmt.Errorf("sample table sizes: %w", err)
	}
	return nil
}

// Compact removes tombstones from the live table, where there are enough of
// them to slow anything down. Merging everything of a family at once is what
// makes it safe: a tombstone never disappears before the older row it hides.
func (s *Store) Compact(ctx context.Context) error {
	const worthwhile = 10 // Percent.
	parts, err := fetch[struct {
		Family string `ch:"family"`
		ID     string `ch:"id"`
	}](Background(ctx), s, fmt.Sprintf(`SELECT toString(any(family)) AS family, _partition_id AS id FROM rib GROUP BY id
		HAVING countIf(withdrawn = 1) * 100 >= count() * %d ORDER BY count()`, worthwhile), newQuery())
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range parts {
		if err := s.conn.Exec(lasting(ctx), "OPTIMIZE TABLE rib PARTITION ID '"+p.ID+"' FINAL CLEANUP"); err != nil {
			errs = append(errs, fmt.Errorf("compact live table of %s: %w", p.Family, err))
		}
	}
	return errors.Join(errs...)
}
