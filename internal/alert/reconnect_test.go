package alert_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/alert"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/jobs"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// router plays one session after another, the way ingest records them.
type router struct {
	*lab
	hook *hook
	run  *jobs.Runner
	peer metastore.Peer
}

func newRouter(t *testing.T, s metastore.Selector) *router {
	l, h := newLab(t), newHook(t)
	r := &router{lab: l, hook: h, run: &jobs.Runner{Routes: l.routes, Meta: l.meta, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	require.NoError(t, l.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	l.rule("routes", "route", l.destination(alert.Webhook, &alert.Target{URL: h.URL, Secret: "s"}), s)
	return r
}

func (r *router) up() {
	now := time.Now()
	r.peer = metastore.Peer{Collector: "col-1", ID: "p1", RouterName: "rr1", Families: []string{"ipv4-unicast"}, Since: now, SessionID: now.UnixNano(), TableID: now.UnixNano()}
	require.NoError(r.t, r.meta.PeerUp(r.t.Context(), &r.peer))
	r.feed.Peer = &pb.Peer{Id: "p1", RouterName: "rr1", SessionId: uint64(now.UnixNano())}
}

func (r *router) sweep(family string, before int64, ifLeft bool) {
	require.NoError(r.t, r.meta.QueueSweep(r.t.Context(), &metastore.Sweep{Collector: "col-1", PeerID: "p1", Family: family, Before: before, Seq: time.Now().UnixNano()}, ifLeft))
}

func (r *router) complete() {
	r.sweep("ipv4-unicast", r.peer.TableID, true)
	require.NoError(r.t, r.meta.PeerSynced(r.t.Context(), "col-1", "p1", r.peer.SessionID, time.Now()))
}

func (r *router) down() {
	r.sweep("", r.peer.SessionID+1, false)
	require.NoError(r.t, r.meta.PeerDown(r.t.Context(), &r.peer, time.Now(), "lost"))
}

// kept ends the session while the collector keeps its routes.
func (r *router) kept() {
	require.NoError(r.t, r.meta.PeerKept(r.t.Context(), &r.peer, time.Now(), "lost"))
}

// lost gives up the routes that were kept.
func (r *router) lost() {
	r.sweep("", r.peer.TableID+1, false)
	require.NoError(r.t, r.meta.TableLost(r.t.Context(), &r.peer))
}

// back goes on with the table of the last session.
func (r *router) back() {
	now := time.Now()
	r.peer.Since, r.peer.SessionID = now, now.UnixNano()
	require.NoError(r.t, r.meta.PeerUp(r.t.Context(), &r.peer))
	r.feed.Peer = &pb.Peer{Id: "p1", RouterName: "rr1", SessionId: uint64(now.UnixNano()), TableId: uint64(r.peer.TableID)}
}

func (r *router) announce(nlri string, opts ...testdb.Option) {
	r.feed.Announce(time.Now(), "ipv4-unicast", "", nlri, opts...)
}

func (r *router) withdraw(nlri string) { r.feed.Withdraw(time.Now(), "ipv4-unicast", "", nlri) }

// told cleans up, runs the rules and returns what was sent since the last time.
func (r *router) told() []string {
	r.t.Helper()
	require.NoError(r.t, r.run.Withdraw(r.t.Context(), time.Now()))
	// Late enough for all that is stored by now, and no later: the rule goes on
	// from there.
	end := time.Now().Add(1200 * time.Millisecond)
	require.NoError(r.t, r.d.Run(r.t.Context(), end.Add(3*time.Second)))
	time.Sleep(time.Until(end))
	r.hook.mu.Lock()
	defer r.hook.mu.Unlock()
	out := r.hook.titles
	r.hook.titles = nil
	return out
}

// A lost session says nothing about its routes. What differs once the router is
// back does.
func TestReconnect(t *testing.T) {
	r := newRouter(t, metastore.Selector{Query: "within:20.0.0.0/8"})
	r.up()
	for _, p := range []string{"20.1.0.0/16", "20.2.0.0/16", "20.3.0.0/16", "20.4.0.0/16"} {
		r.announce(p)
	}
	assert.Empty(t, r.told(), "the first table is not news, even before it is complete")
	r.complete()
	assert.Empty(t, r.told())
	r.withdraw("20.4.0.0/16")
	r.announce("20.5.0.0/16")
	assert.Equal(t, []string{"rr1 withdrew 20.4.0.0/16", "rr1 announced 20.5.0.0/16 via 192.0.2.1, AS path 65001 65002"}, r.told())

	r.down()
	assert.Empty(t, r.told(), "the session is gone, the routes may not be")
	r.up()
	r.announce("20.1.0.0/16")
	assert.Empty(t, r.told())
	r.down() // Before the table was complete.
	assert.Empty(t, r.told())
	r.up()
	r.announce("20.1.0.0/16")
	r.announce("20.2.0.0/16", testdb.Path("65001 65009", 65001, 65009))
	r.announce("20.4.0.0/16")
	r.announce("20.6.0.0/16")
	assert.Equal(t, []string{
		"rr1 announced 20.2.0.0/16 via 192.0.2.1, AS path 65001 65009",
		"rr1 announced 20.4.0.0/16 via 192.0.2.1, AS path 65001 65002",
		"rr1 announced 20.6.0.0/16 via 192.0.2.1, AS path 65001 65002",
	}, r.told())
	r.complete()
	assert.ElementsMatch(t, []string{"rr1 withdrew 20.3.0.0/16", "rr1 withdrew 20.5.0.0/16"}, r.told(), "they did not come back")

	// Once more: what is known to be gone is not told again.
	r.down()
	r.up()
	r.announce("20.1.0.0/16")
	r.announce("20.2.0.0/16", testdb.Path("65001 65009", 65001, 65009))
	r.announce("20.3.0.0/16")
	r.announce("20.4.0.0/16")
	r.complete()
	assert.ElementsMatch(t, []string{"rr1 announced 20.3.0.0/16 via 192.0.2.1, AS path 65001 65002", "rr1 withdrew 20.6.0.0/16"}, r.told())
}

// A collector that restarts leaves no withdrawals behind.
func TestReconnectWithoutEnd(t *testing.T) {
	r := newRouter(t, metastore.Selector{Query: "within:20.0.0.0/8"})
	r.up()
	r.announce("20.1.0.0/16")
	r.announce("20.2.0.0/16")
	r.complete()
	assert.Empty(t, r.told())
	r.up()
	r.announce("20.1.0.0/16")
	r.complete()
	assert.Equal(t, []string{"rr1 withdrew 20.2.0.0/16"}, r.told())
}

// The daily snapshot may fall into the time without the session.
func TestReconnectAfterSnapshot(t *testing.T) {
	r := newRouter(t, metastore.Selector{Query: "within:20.0.0.0/8"})
	r.up()
	r.announce("20.1.0.0/16")
	r.complete()
	r.down()
	assert.Empty(t, r.told())
	require.NoError(t, r.routes.Keyframe(t.Context(), time.Now(), nil))
	r.up()
	r.announce("20.1.0.0/16")
	r.complete()
	assert.Empty(t, r.told())
}

// A withdrawal names only the prefix. Whether it matches follows from what the
// route was like.
func TestWithdrawalMatchesWhatItWas(t *testing.T) {
	r := newRouter(t, metastore.Selector{Query: "origin:65002", Events: []string{"withdraw"}})
	r.up()
	r.announce("20.1.0.0/16")
	r.announce("20.2.0.0/16", testdb.Path("65001 65009", 65001, 65009))
	r.complete()
	assert.Empty(t, r.told())
	r.withdraw("20.1.0.0/16")
	r.withdraw("20.2.0.0/16")
	assert.Equal(t, []string{"rr1 withdrew 20.1.0.0/16"}, r.told())
}

// A router that stays away is told once, with what went along.
func TestRouterStaysAway(t *testing.T) {
	alert.Away(t, 3*time.Second)
	r := newRouter(t, metastore.Selector{Query: "origin:65002", Events: []string{"withdraw"}})
	r.up()
	r.announce("20.1.0.0/16")
	r.announce("20.2.0.0/16")
	r.announce("20.3.0.0/16", testdb.Path("65001 65009", 65001, 65009))
	r.complete()
	r.withdraw("20.2.0.0/16")
	assert.Equal(t, []string{"rr1 withdrew 20.2.0.0/16"}, r.told())
	r.announce("20.4.0.0/16")
	r.down()
	assert.Empty(t, r.told(), "it may be back in a moment")
	time.Sleep(3 * time.Second)
	assert.Equal(t, []string{"rr1 has been away for 3 seconds. 2 routes that match went with it: 20.1.0.0/16, 20.4.0.0/16"}, r.told())
	assert.Empty(t, r.told(), "once is enough")
	r.up()
	r.announce("20.1.0.0/16")
	r.complete()
	assert.Equal(t, []string{"rr1 withdrew 20.4.0.0/16"}, r.told())

	// Away again, and back before anybody has to know.
	r.down()
	r.up()
	r.announce("20.1.0.0/16")
	r.complete()
	time.Sleep(3 * time.Second)
	assert.Empty(t, r.told())
}

// While the routes of a lost session are kept, only the session is news.
func TestRoutesAreKept(t *testing.T) {
	alert.Away(t, 2*time.Second)
	r := newRouter(t, metastore.Selector{Query: "origin:65002", Events: []string{"withdraw"}})
	rules, err := r.meta.AlertRules(t.Context())
	require.NoError(t, err)
	r.rule("sessions", "session", *rules[0].DestinationID, metastore.Selector{Events: []string{"down"}})
	r.up()
	for _, p := range []string{"20.1.0.0/16", "20.2.0.0/16", "20.3.0.0/16"} {
		r.announce(p)
	}
	r.complete()
	assert.Empty(t, r.told())
	r.kept()
	time.Sleep(3 * time.Second) // Session events are read once they are settled.
	first := r.told()
	require.Len(t, first, 1)
	assert.Contains(t, first[0], "rr1")
	assert.NotContains(t, first[0], "20.1")
	assert.Empty(t, r.told(), "the usual time is over, the routes are still here")
	r.back()
	r.complete()
	key := xxhash.Sum64String("ipv4-unicast||20.2.0.0/16\x00\x00\x00\x00")
	require.NoError(t, r.meta.QueueMissing(t.Context(), "col-1", "p1", time.Now().UnixNano(), []uint64{key}))
	assert.Equal(t, []string{"rr1 withdrew 20.2.0.0/16"}, r.told(), "it did not come back")

	r.kept()
	time.Sleep(4 * time.Second)
	assert.Len(t, r.told(), 1)
	assert.Empty(t, r.told())
	r.lost()
	said := r.told()
	require.Len(t, said, 1)
	assert.Regexp(t, `^rr1 has been away for ([5-9]|1\d) seconds\. 2 routes that match went with it: 20\.1\.0\.0/16, 20\.3\.0\.0/16$`, said[0])
	assert.Empty(t, r.told(), "once is enough")
}

// The withdrawal may take longer than the rules wait. They must not look before.
func TestLostRoutesAreWithdrawnLate(t *testing.T) {
	alert.Away(t, time.Second)
	r := newRouter(t, metastore.Selector{Query: "origin:65002", Events: []string{"withdraw"}})
	r.up()
	r.announce("20.1.0.0/16")
	r.complete()
	assert.Empty(t, r.told())
	r.kept()
	assert.Empty(t, r.told())
	r.lost()
	for range 2 {
		time.Sleep(2 * time.Second)
		require.NoError(t, r.d.Run(t.Context(), time.Now().Add(3*time.Second)))
	}
	require.Len(t, r.told(), 1)
}
