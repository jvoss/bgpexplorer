package collector_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

const hold = 5 * time.Minute

// broken refuses batches while it is asked to.
type broken struct {
	mu      sync.Mutex
	batches []*pb.Batch
	fail    bool
	full    time.Duration
}

func (b *broken) Put(x *pb.Batch) error {
	b.mu.Lock()
	full := b.full
	b.full = 0
	b.mu.Unlock()
	time.Sleep(full)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail {
		return errors.New("no space left")
	}
	b.batches = append(b.batches, x)
	return nil
}

func (*broken) Pending() int { return 0 }

func (*broken) Took() time.Duration { return 0 }

func (b *broken) refuse(yes bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = yes
}

// stall makes the next batch wait.
func (b *broken) stall(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.full = d
}

func (b *broken) all() []*pb.Batch {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.batches)
}

// keeper is a pipeline that keeps tables, with a router that comes and goes.
type keeper struct {
	*collector.Pipeline
	t    *testing.T
	sink *broken
	seen int // Batches that were looked at.
}

func keeping(t *testing.T, limit int, f func(k *keeper)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := &broken{}
		k := &keeper{t: t, sink: s, Pipeline: collector.NewPipeline(s, 7, limit, collector.NewMetrics(prometheus.NewRegistry()), quiet)}
		k.Hold(hold)
		stop, done := make(chan struct{}), make(chan struct{})
		go func() { k.Run(stop); close(done) }()
		f(k)
		close(stop)
		<-done
	})
}

// up starts a session. What makes it differ from the usual one goes into with.
func (k *keeper) up(with ...func(*pb.Peer)) *pb.Peer {
	pr := &pb.Peer{
		Id: "p1", Router: "10.0.0.1", RouterName: "rr1", Asn: 65000, BgpId: "10.0.0.1", Families: []string{"ipv4-unicast", "vpnv4"},
		SessionId: uint64(time.Now().UnixNano()),
	}
	for _, f := range with {
		f(pr)
	}
	k.PeerUp(pr)
	return pr
}

func (k *keeper) table(pr *pb.Peer, from, to int, a uint64) {
	k.t.Helper()
	for i := from; i < to; i++ {
		require.NoError(k.t, k.Update(pr, attrs(a), numbered(i)))
	}
}

func numbered(i int) []*pb.Route { return nlri(fmt.Sprintf("10.%d.%d.0/24", i>>8, i&255)) }

func (k *keeper) complete(pr *pb.Peer) {
	k.EndOfRib(pr, "ipv4-unicast")
	k.EndOfRib(pr, "vpnv4")
}

// sent is what went to the server since the last look, apart from sizes.
type sent struct {
	routes   []*pb.Route
	tables   map[uint64]int // Routes by table.
	controls []*pb.Control
}

func (s *sent) missing() (keys []uint64, pieces []int) {
	for _, c := range s.controls {
		if m := c.GetMissing(); m != nil {
			keys = append(keys, m.GetKeys()...)
			pieces = append(pieces, len(m.GetKeys()))
		}
	}
	return keys, pieces
}

func (s *sent) lost() (out []*pb.TableLost) {
	for _, c := range s.controls {
		if l := c.GetTableLost(); l != nil {
			out = append(out, l)
		}
	}
	return out
}

func (s *sent) downs() (kept []bool) {
	for _, c := range s.controls {
		if d := c.GetPeerDown(); d != nil {
			kept = append(kept, d.GetKept())
		}
	}
	return kept
}

func (k *keeper) after(d time.Duration) *sent {
	time.Sleep(d)
	synctest.Wait()
	k.Flush()
	out := &sent{tables: map[uint64]int{}}
	all := k.sink.all()
	for _, b := range all[k.seen:] {
		out.routes = append(out.routes, b.GetRoutes()...)
		for _, r := range b.GetRoutes() {
			out.tables[b.GetPeers()[r.GetPeer()].GetTableId()]++
		}
		for _, c := range b.GetControls() {
			if c.GetTableSizes() == nil {
				out.controls = append(out.controls, c)
			}
		}
	}
	k.seen = len(all)
	return out
}

// key is what the server computes as well.
func key(r *pb.Route) uint64 {
	return xxhash.Sum64(binary.BigEndian.AppendUint32([]byte(r.GetFamily()+"|"+r.GetRd()+"|"+r.GetNlri()), r.GetPathId()))
}

func TestSameTableSendsNothing(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		first := k.up()
		k.table(first, 0, 1000, 1)
		k.complete(first)
		assert.Len(t, k.after(time.Minute).routes, 1000)
		k.PeerDown(first, "read header: EOF", speaker.Broken)
		assert.Equal(t, []bool{true}, k.after(0).downs())
		assert.Equal(t, 1, k.Kept())
		time.Sleep(time.Minute)
		again := k.up()
		assert.Equal(t, first.GetSessionId(), again.GetTableId())
		assert.NotEqual(t, first.GetSessionId(), again.GetSessionId())
		assert.Zero(t, k.Kept())
		k.table(again, 0, 1000, 1)
		k.complete(again)
		got := k.after(10 * time.Minute)
		assert.Empty(t, got.routes)
		assert.Len(t, got.controls, 3, "it came up and two families are complete")
	})
}

func TestOnlyDifferencesAreSent(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 1000, 1)
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(time.Minute)
		table := pr.GetTableId()
		pr = k.up()
		k.table(pr, 0, 998, 1)
		k.table(pr, 998, 999, 2)
		k.table(pr, 1000, 1001, 1)
		k.EndOfRib(pr, "ipv4-unicast")
		got := k.after(0)
		assert.Equal(t, map[uint64]int{table: 2}, got.tables)
		keys, _ := got.missing()
		assert.Empty(t, keys, "it can still be of the other family")
		k.EndOfRib(pr, "vpnv4")
		got = k.after(0)
		keys, _ = got.missing()
		assert.Equal(t, []uint64{key(numbered(999)[0])}, keys)
		require.Len(t, got.controls, 2)
		assert.NotNil(t, got.controls[1].GetEndOfRib(), "the table is complete after that")
		k.table(pr, 999, 1000, 1)
		assert.Len(t, k.after(0).routes, 1, "it is new when it comes later")
	})
}

func TestWithdrawalWhileTheTableReturns(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 2, 1)
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(time.Minute)
		pr = k.up()
		w := numbered(0)
		w[0].Withdrawn = true
		require.NoError(t, k.Update(pr, nil, w))
		k.table(pr, 1, 2, 1)
		k.complete(pr)
		got := k.after(0)
		require.Len(t, got.routes, 1)
		assert.True(t, got.routes[0].GetWithdrawn())
		keys, _ := got.missing()
		assert.Empty(t, keys)
	})
}

func TestTableIsLostAfterTheWait(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		first := k.up()
		k.table(first, 0, 1000, 1)
		k.complete(first)
		k.after(time.Minute)
		dropped := time.Now()
		k.PeerDown(first, "", speaker.Broken)
		assert.Empty(t, k.after(hold-time.Second).lost())
		got := k.after(2 * time.Second).lost()
		require.Len(t, got, 1)
		assert.WithinDuration(t, dropped, time.Unix(0, int64(got[0].GetDropped())), time.Millisecond)
		assert.Equal(t, first.GetTableId(), got[0].GetPeer().GetTableId())
		time.Sleep(time.Minute)
		again := k.up()
		k.table(again, 0, 1000, 1)
		k.complete(again)
		rest := k.after(time.Hour)
		assert.Equal(t, map[uint64]int{again.GetSessionId(): 1000}, rest.tables)
		assert.Empty(t, rest.lost())
	})
}

func TestGoneIsNotKept(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Gone)
		got := k.after(time.Hour)
		assert.Equal(t, []bool{false}, got.downs())
		assert.Empty(t, got.lost())
		again := k.up()
		k.table(again, 0, 10, 1)
		assert.Equal(t, map[uint64]int{again.GetSessionId(): 10}, k.after(0).tables)
	})
}

func TestHoldOfZeroKeepsNothing(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.Hold(0)
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		assert.Equal(t, []bool{false}, k.after(0).downs())
		assert.Zero(t, k.Kept())
	})
}

func TestHoldSetToZeroLosesKeptTables(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		assert.Empty(t, k.after(time.Minute).lost())
		k.Hold(0)
		assert.Len(t, k.after(time.Second).lost(), 1)
		assert.Zero(t, k.Kept())
	})
}

func TestAnEmptyTableIsNotKept(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.PeerDown(k.up(), "", speaker.Broken)
		assert.Equal(t, []bool{false}, k.after(0).downs())
	})
}

func TestDropsDoNotRenewTheWait(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		start := time.Now()
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken) // At 0.
		var last time.Time
		for _, at := range []time.Duration{2 * time.Minute, 4 * time.Minute} {
			time.Sleep(time.Until(start.Add(at - time.Second)))
			pr = k.up()
			k.table(pr, 0, 5, 1)
			time.Sleep(time.Second)
			last = time.Now()
			k.PeerDown(pr, "", speaker.Broken)
		}
		assert.Empty(t, k.after(time.Until(start.Add(hold-time.Second))).lost())
		got := k.after(2 * time.Second).lost()
		require.Len(t, got, 1)
		assert.WithinDuration(t, last, time.Unix(0, int64(got[0].GetDropped())), time.Millisecond)

		// A table that was complete again starts a new wait.
		pr = k.up()
		k.table(pr, 0, 10, 1)
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(4 * time.Minute)
		pr = k.up()
		k.table(pr, 0, 10, 1)
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken)
		assert.Empty(t, k.after(4*time.Minute).lost())
	})
}

// A session that is back can be older than the wait when it drops again.
func TestDropAfterTheWaitIsNotKept(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(4 * time.Minute)
		table := pr.GetTableId()
		pr = k.up()
		k.after(2 * time.Minute)
		k.PeerDown(pr, "", speaker.Broken)
		got := k.after(time.Hour)
		assert.Equal(t, []bool{false}, got.downs())
		assert.Equal(t, table, got.controls[0].GetPeerDown().GetPeer().GetTableId(), "the server withdraws all of it")
		assert.Empty(t, got.lost())
	})
}

func TestRouterWithoutEndOfRIB(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(time.Minute)
		pr = k.up()
		k.table(pr, 0, 9, 1)
		keys, _ := k.after(5*time.Minute - time.Second).missing()
		assert.Empty(t, keys)
		keys, _ = k.after(2 * time.Second).missing()
		assert.Equal(t, []uint64{key(numbered(9)[0])}, keys)
		k.complete(pr)
		keys, _ = k.after(time.Hour).missing()
		assert.Empty(t, keys, "only once")
	})
}

func TestEmptyTableComesBack(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		for i := range 25 {
			rs := make([]*pb.Route, 10000)
			for j := range rs {
				rs[j] = &pb.Route{Family: "vpnv4", Rd: fmt.Sprintf("65000:%d", i), Nlri: numbered(j)[0].GetNlri()}
			}
			require.NoError(t, k.Update(pr, attrs(1), rs))
		}
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(time.Minute)
		k.complete(k.up())
		_, pieces := k.after(0).missing()
		assert.Equal(t, []int{100000, 100000, 50000}, pieces)
	})
}

func TestChangeThatIsUndone(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 1, 1)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(0)
		pr = k.up()
		k.table(pr, 0, 1, 1)
		assert.Empty(t, k.after(0).routes, "nobody saw the change")
		k.PeerDown(pr, "", speaker.Broken)
		pr = k.up()
		k.table(pr, 0, 1, 2)
		assert.Len(t, k.after(0).routes, 1)
		k.PeerDown(pr, "", speaker.Broken)
		pr = k.up()
		k.table(pr, 0, 1, 1)
		assert.Len(t, k.after(0).routes, 1, "the server knows the other one")
	})
}

func TestAnotherNameStartsANewTable(t *testing.T) {
	for name, change := range map[string]func(*pb.Peer){
		"name":      func(p *pb.Peer) { p.RouterName = "rr2" },
		"AS":        func(p *pb.Peer) { p.Asn = 65001 },
		"router ID": func(p *pb.Peer) { p.BgpId = "10.0.0.2" },
		"families":  func(p *pb.Peer) { p.Families = []string{"ipv4-unicast"} },
	} {
		t.Run(name, func(t *testing.T) {
			keeping(t, 0, func(k *keeper) {
				pr := k.up()
				k.table(pr, 0, 10, 1)
				k.PeerDown(pr, "", speaker.Broken)
				k.after(time.Minute)
				again := k.up(change)
				k.table(again, 0, 10, 1)
				got := k.after(time.Hour)
				assert.Equal(t, map[uint64]int{again.GetSessionId(): 10}, got.tables)
				require.Len(t, got.lost(), 1)
				assert.Equal(t, pr.GetTableId(), got.lost()[0].GetPeer().GetTableId())
			})
		})
	}
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		again := k.up(func(p *pb.Peer) { p.Families = []string{"vpnv4", "ipv4-unicast"} })
		assert.Equal(t, pr.GetTableId(), again.GetTableId(), "their order means nothing")
	})
}

func TestRenew(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		again := func(pr *pb.Peer) *pb.Peer {
			k.table(pr, 0, 10, 1)
			k.PeerDown(pr, "", speaker.Broken)
			k.after(time.Minute)
			return k.up()
		}
		first := k.up()
		k.Renew([]string{"p1"})
		second := again(first)
		assert.Equal(t, second.GetSessionId(), second.GetTableId())
		assert.Equal(t, second.GetTableId(), again(second).GetTableId(), "once is enough")
	})
}

func TestLostBatchStartsANewTable(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 5, 1)
		k.after(time.Minute)
		k.sink.refuse(true)
		k.table(pr, 5, 10, 1)
		k.after(0)
		k.sink.refuse(false)
		k.PeerDown(pr, "", speaker.Broken)
		assert.Equal(t, []bool{false}, k.after(0).downs())
		pr = k.up()
		k.table(pr, 0, 10, 1)
		assert.Len(t, k.after(0).routes, 10)
		k.PeerDown(pr, "", speaker.Broken)
		assert.Equal(t, []bool{true}, k.after(0).downs(), "the new table is whole")

		k.Doubt() // A file on disk turned out to be damaged.
		pr = k.up()
		k.table(pr, 0, 10, 1)
		got := k.after(0)
		assert.Len(t, got.routes, 10)
		assert.Len(t, got.lost(), 1)
	})
}

// The last changes of a session may still wait when a new one replaces it.
func TestUnnoticedEnd(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("lost batch ", fail), func(t *testing.T) {
			keeping(t, 0, func(k *keeper) {
				first := k.up()
				k.table(first, 0, 10, 1)
				k.after(time.Minute)
				k.table(first, 10, 20, 1)
				k.sink.refuse(fail)
				again := k.up()
				k.sink.refuse(false)
				k.PeerDown(first, "hold timer expired", speaker.Broken)
				require.Error(t, k.Update(first, attrs(2), numbered(1)))
				k.table(again, 0, 20, 1)
				k.complete(again)
				got := k.after(time.Hour)
				assert.Empty(t, got.downs())
				assert.Empty(t, got.lost())
				if fail {
					assert.Equal(t, map[uint64]int{again.GetSessionId(): 20}, got.tables)
				} else {
					assert.Equal(t, map[uint64]int{first.GetTableId(): 10}, got.tables)
				}
			})
		})
	}
}

// One router cannot make the collector remember more than twice what it may send.
func TestKeptTablesAreBounded(t *testing.T) {
	keeping(t, 10, func(k *keeper) {
		for i := range 6 {
			pr := k.up(func(p *pb.Peer) { p.Id = fmt.Sprint("view", i) })
			k.table(pr, 0, 10, 1)
			k.PeerDown(pr, "", speaker.Broken)
		}
		assert.Equal(t, []bool{true, true, true, true, false, false}, k.after(0).downs())
		k.after(hold + time.Second)
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		assert.Equal(t, []bool{true}, k.after(0).downs(), "there is room again")
	})
}

// The same holds for sessions that replace each other without an end.
func TestReplacedTablesAreBounded(t *testing.T) {
	keeping(t, 10, func(k *keeper) {
		for i := range 10 {
			k.table(k.up(), i*10, i*10+10, 1)
		}
		k.ReportSizes()
		all := k.sink.all()
		cs := all[len(all)-1].GetControls()
		var n uint64
		for _, x := range cs[len(cs)-1].GetTableSizes().GetSizes() {
			n += x.GetRoutes()
		}
		assert.LessOrEqual(t, n, uint64(50))
	})
}

// The server compares a report with the routes that are older than it. One that
// arrives during the count must not be older.
func TestReportsCountAllBeforeThem(t *testing.T) {
	s := &broken{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	up := func(id string) *pb.Peer {
		pr := &pb.Peer{Id: id, Router: "10.0.0.1", SessionId: uint64(time.Now().UnixNano()), Families: []string{"ipv4-unicast"}}
		p.PeerUp(pr)
		return pr
	}
	for i := range 3000 {
		up(fmt.Sprint("idle", i))
	}
	busy := up("busy")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				_ = p.Update(busy, attrs(1), nlri(fmt.Sprintf("10.%d.%d.%d/32", i>>16&255, i>>8&255, i&255)))
				time.Sleep(20 * time.Microsecond)
			}
		}
	}()
	for range 50 {
		p.ReportSizes()
	}
	close(stop)
	<-done
	p.Flush()
	var times []uint64
	for _, b := range s.all() {
		for _, r := range b.GetRoutes() {
			times = append(times, r.GetSeq())
		}
	}
	short := 0
	for _, b := range s.all() {
		for _, c := range b.GetControls() {
			for _, x := range c.GetTableSizes().GetSizes() {
				if x.GetPeerId() != "busy" || x.GetFamily() == "" {
					continue
				}
				before := uint64(0)
				for _, at := range times {
					if at <= c.GetSeq() {
						before++
					}
				}
				if x.GetRoutes() < before {
					short++
				}
			}
		}
	}
	assert.Zero(t, short, "reports that lack a route which is older")
}

// People see the size of a table, which must not shrink while it returns.
func TestSizeOfATableThatReturns(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		pr := k.up()
		k.table(pr, 0, 10, 1)
		k.PeerDown(pr, "", speaker.Broken)
		pr = k.up()
		k.table(pr, 0, 3, 1)
		size := func() uint64 {
			k.ReportSizes()
			all := k.sink.all()
			cs := all[len(all)-1].GetControls()
			for _, x := range cs[len(cs)-1].GetTableSizes().GetSizes() {
				if x.GetFamily() == "ipv4-unicast" {
					return x.GetRoutes()
				}
			}
			return 0
		}
		assert.Equal(t, uint64(10), size())
		k.complete(pr)
		assert.Equal(t, uint64(3), size())
	})
}

// A collector that starts while the server is away does not know whether the
// server can still take over kept tables.
func TestTheWaitIsNotRemembered(t *testing.T) {
	dir := t.TempDir()
	c, err := load(t, dir, `
id: edge-1
server: {address: "127.0.0.1:1", insecure: true}
spool: {dir: DIR}
bmp: {listen: "127.0.0.1:0"}
`)
	require.NoError(t, err)
	col, err := collector.New(t.Context(), c, quiet)
	require.NoError(t, err)
	wait := uint32(300)
	assert.Empty(t, col.Manage(&pb.Config{Revision: "r1", HoldRoutes: &wait, Renew: []string{"p1"}}).GetProblem())
	b, err := os.ReadFile(filepath.Join(dir, "managed.pb"))
	require.NoError(t, err)
	got := &pb.Config{}
	require.NoError(t, proto.Unmarshal(b, got))
	assert.Equal(t, "r1", got.GetRevision())
	assert.Nil(t, got.HoldRoutes)
	assert.Empty(t, got.GetRenew())
}

// A router that has just started says End-of-RIB as soon as it has sent what it
// knows by then, and goes on as it learns the rest.
func TestEarlyEndOfRIB(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.SettleAfter(collector.DefaultSettle)
		pr := k.up()
		k.table(pr, 0, 4000, 1)
		k.complete(pr)
		k.after(2 * time.Minute)
		k.PeerDown(pr, "read header: EOF", speaker.Broken)
		k.after(50 * time.Second)

		pr = k.up()
		k.table(pr, 0, 1000, 1)
		time.Sleep(13 * time.Second)
		k.complete(pr)
		for from := 1000; from < 3990; from += 500 {
			time.Sleep(25 * time.Second) // The longest pause that was seen.
			k.table(pr, from, min(from+500, 3990), 1)
		}
		got := k.after(59 * time.Second)
		keys, _ := got.missing()
		assert.Empty(t, keys, "the rest may still come")
		assert.Empty(t, got.routes)
		assert.Len(t, got.controls, 1, "it is up, and not complete")

		got = k.after(2 * time.Second)
		keys, _ = got.missing()
		assert.Len(t, keys, 10, "these are gone")
		assert.Len(t, got.controls, 3, "two families are complete after that")
		assert.Empty(t, k.after(time.Hour).controls, "only once")
	})
}

// Routes that come and go all the time must not look like a table on its way.
func TestChangesDoNotKeepATableOpen(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.SettleAfter(collector.DefaultSettle)
		pr := k.up()
		k.table(pr, 0, 5000, 1)
		k.complete(pr)
		for i := range 13 {
			time.Sleep(5 * time.Second)
			k.table(pr, 5000+i%3, 5001+i%3, uint64(i))
		}
		assert.Len(t, k.after(0).controls, 3)
	})
}

// The server cleans up after five minutes itself.
func TestATableIsNotOpenForever(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.SettleAfter(collector.DefaultSettle)
		pr := k.up()
		k.complete(pr)
		for i := range 29 {
			time.Sleep(10 * time.Second)
			k.table(pr, i*10, i*10+10, 1)
		}
		assert.Len(t, k.after(9*time.Second).controls, 1)
		assert.Len(t, k.after(2*time.Second).controls, 2)
		k.complete(pr)
		assert.Len(t, k.after(time.Minute).controls, 2, "a router may say it again later")
	})
}

// Nothing is open when every route is back, so nobody needs to wait.
func TestAWholeTableIsCompleteAtOnce(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.SettleAfter(collector.DefaultSettle)
		pr := k.up()
		k.table(pr, 0, 1000, 1)
		k.complete(pr)
		k.after(2 * time.Minute)
		k.PeerDown(pr, "", speaker.Broken)
		k.after(time.Minute)
		pr = k.up()
		k.table(pr, 0, 1000, 1)
		k.complete(pr)
		assert.Len(t, k.after(0).controls, 3)
	})
}

func TestDropBeforeTheTableSettles(t *testing.T) {
	keeping(t, 0, func(k *keeper) {
		k.SettleAfter(collector.DefaultSettle)
		pr := k.up()
		k.table(pr, 0, 1000, 1)
		k.complete(pr)
		k.PeerDown(pr, "", speaker.Broken)
		got := k.after(2 * time.Minute)
		assert.Len(t, got.controls, 2, "up and down, never complete")
		again := k.up()
		assert.Equal(t, pr.GetTableId(), again.GetTableId())
		k.table(again, 0, 1000, 1)
		k.complete(again)
		got = k.after(0)
		assert.Empty(t, got.routes)
		assert.Len(t, got.controls, 3)
	})
}

// Nothing is read from a router while the spool is full. In real time, because
// goroutines that wait for a lock do not let the clock of synctest go on.
func TestAFullSpoolIsNoPause(t *testing.T) {
	t.Parallel()
	s := &broken{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	p.SettleAfter(3 * time.Second)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { p.Run(stop); close(done) }()
	defer func() { close(stop); <-done }()
	complete := func() bool {
		return slices.ContainsFunc(s.all(), func(b *pb.Batch) bool {
			return slices.ContainsFunc(b.GetControls(), func(c *pb.Control) bool { return c.GetEndOfRib() != nil })
		})
	}
	pr := peer()
	pr.Families = []string{"ipv4-unicast"}
	p.PeerUp(pr)
	for i := range 3000 {
		require.NoError(t, p.Update(pr, attrs(1), numbered(i)))
	}
	p.EndOfRib(pr, "ipv4-unicast")
	s.stall(5 * time.Second)
	p.Flush()
	require.NoError(t, p.Update(pr, attrs(1), numbered(3000)))
	time.Sleep(1500 * time.Millisecond)
	assert.False(t, complete(), "the router could not send for so long")
	assert.Eventually(t, complete, 5*time.Second, 50*time.Millisecond)
}
