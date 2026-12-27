package live_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func start(t *testing.T, bus live.Bus) (*live.Hub, *live.Publisher) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	h, p := live.NewHub(bus, quiet), live.NewPublisher(bus, quiet)
	done := make(chan struct{}, 2)
	probe, stop := h.Subscribe("")
	go func() { h.Run(ctx); done <- struct{}{} }()
	go func() { p.Run(ctx); done <- struct{}{} }()
	t.Cleanup(func() { cancel(); <-done; <-done })
	assert.Equal(t, []string{live.Resync}, next(t, probe).Topics, "a new connection may have missed something")
	stop()
	return h, p
}

func next(t *testing.T, s *live.Subscriber) live.Update {
	t.Helper()
	select {
	case <-s.Ready():
		return s.Take()
	case <-time.After(5 * time.Second):
		t.Fatal("nothing arrived")
		return live.Update{}
	}
}

func TestLimitedPages(t *testing.T) {
	h := live.NewHub(nil, quiet)
	may, stop := h.Subscribe("20.1.2.3")
	defer stop()
	may.Limit(true, false)
	mayNot, stop := h.Subscribe("10.66.0.0/16")
	defer stop()
	mayNot.Limit(false, false)
	h.Receive(`{"topic":"alerts"}`)
	h.Receive(`{"topic":"routes","n":7,"k":["30.0.0.0/8"]}`)
	assert.Equal(t, live.Update{Topics: []string{live.Routes}, Watched: true}, next(t, mayNot), "it says the same whatever changed")
	select {
	case <-may.Ready():
		t.Fatal("told about routes that are not on the page")
	default:
	}
	h.Receive(`{"topic":"routes","n":7,"k":["20.0.0.0/8"]}`)
	assert.Equal(t, live.Update{Topics: []string{live.Routes}, Watched: true}, next(t, may), "no count of the whole network")
	h.Receive(`{"topic":"vrfs"}`)
	h.Receive(`{"topic":"theme"}`)
	assert.Equal(t, live.Update{Topics: []string{live.Theme}}, next(t, may), "the colors are for everybody")
}

// Guests learn how much moves in what they may see, and that alone.
func TestLimitedPagesCount(t *testing.T) {
	h := live.NewHub(nil, quiet)
	s, stop := h.Subscribe("20.1.2.3")
	defer stop()
	s.Limit(true, true)
	h.Receive(`{"topic":"routes","n":7,"o":2,"k":["30.0.0.0/8"]}`)
	assert.Equal(t, live.Update{Topics: []string{}, Routes: 2}, next(t, s), "nothing to load again")
	h.Receive(`{"topic":"routes","n":7,"o":3,"k":["20.0.0.0/8"]}`)
	assert.Equal(t, live.Update{Topics: []string{live.Routes}, Routes: 3, Watched: true}, next(t, s))
	h.Receive(`{"topic":"routes","n":7,"k":["30.0.0.0/8"]}`)
	select {
	case <-s.Ready():
		t.Fatal("told that something changed in a table that is closed")
	default:
	}
}

func TestRouteChangesReachWatchers(t *testing.T) {
	h, p := start(t, testdb.Meta(t))
	subs := map[string]*live.Subscriber{}
	for _, w := range []string{"10.1.2.3", "10.1.2.0/24", "10.1.2.128/25", "10.0.0.0/8", "2001:db8::1", "[2]:[0]:x", "", "192.0.2.1"} {
		s, stop := h.Subscribe(w)
		defer stop()
		subs[w] = s
	}
	p.Changed(3, 0, slices.Values([]string{"10.1.2.0/24", "2001:db8::/32", "[2]:[0]:x", ""}))
	got := map[string]bool{}
	for w, s := range subs {
		u := next(t, s)
		assert.Equal(t, []string{live.Routes}, u.Topics)
		assert.Equal(t, 3, u.Routes)
		got[w] = u.Watched
	}
	assert.Equal(t, map[string]bool{"10.1.2.3": true, "10.1.2.0/24": true, "10.1.2.128/25": true, "10.0.0.0/8": false,
		"2001:db8::1": true, "[2]:[0]:x": true, "": false, "192.0.2.1": false}, got)
}

func TestManyChangesStayBounded(t *testing.T) {
	h, p := start(t, testdb.Meta(t))
	s, stop := h.Subscribe("192.0.2.1")
	defer stop()
	prefixes := func(n int) func(func(string) bool) {
		return func(yield func(string) bool) {
			for i := range n {
				if !yield(fmt.Sprintf("10.%d.%d.0/24", i/256, i%256)) {
					return
				}
			}
		}
	}
	p.Changed(1000, 0, prefixes(1000)) // Needs several notifications.
	u, deadline := next(t, s), time.Now().Add(5*time.Second)
	assert.Equal(t, 1000, u.Routes)
	assert.False(t, u.Watched)
	p.Changed(20000, 0, prefixes(20000)) // A table transfer: too many to name.
	for u.Routes != 20000 && time.Now().Before(deadline) {
		u = next(t, s)
	}
	assert.Equal(t, 20000, u.Routes)
	assert.True(t, u.Watched, "the watched route may be among them")
}

func TestDatabaseChangesAreAnnounced(t *testing.T) {
	m := testdb.Meta(t)
	h, _ := start(t, m)
	s, stop := h.Subscribe("")
	defer stop()
	require.NoError(t, m.CollectorOnline(t.Context(), &metastore.Collector{ID: "c", BootID: 1}))
	assert.Equal(t, []string{"network"}, next(t, s).Topics)
	_, err := m.SaveVRF(t.Context(), &metastore.VRF{Name: "RED", Import: []string{"65000:1"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"vrfs"}, next(t, s).Topics)
}

type broken struct{ tries chan struct{} }

func (broken) Notify(context.Context, string) error { return errors.New("down") }
func (b broken) Listen(_ context.Context, _ func(), receive func(string)) error {
	receive("not json")
	b.tries <- struct{}{}
	return errors.New("down")
}

func TestOutage(t *testing.T) {
	b := broken{make(chan struct{}, 10)}
	ctx, cancel := context.WithCancel(t.Context())
	h, p := live.NewHub(b, quiet), live.NewPublisher(b, quiet)
	done := make(chan struct{}, 2)
	go func() { h.Run(ctx); done <- struct{}{} }()
	go func() { p.Run(ctx); done <- struct{}{} }()
	p.Changed(1, 0, slices.Values([]string{"10.0.0.0/8"}))
	<-b.tries
	<-b.tries // It tries again.
	cancel()
	<-done
	<-done
}
