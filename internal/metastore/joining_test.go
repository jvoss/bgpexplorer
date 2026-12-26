package metastore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

func TestJoining(t *testing.T) {
	m, ctx := testdb.Meta(t), t.Context()
	ask := func(key, from string) (bool, error) {
		return m.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: key, Name: "fra-1", RemoteAddr: from})
	}
	j, err := m.Joining(ctx)
	require.NoError(t, err)
	assert.True(t, j.Enabled, "asking gives nobody access")
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Ranges: []string{}}))
	_, err = ask("k1", "192.0.2.1:99")
	require.ErrorIs(t, err, metastore.ErrClosed)
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Enabled: true, Ranges: []string{"192.0.2.0/24", "2001:db8::/32"}}))
	_, err = ask("k1", "198.51.100.1:99")
	require.ErrorIs(t, err, metastore.ErrClosed, "not from there")
	for range 2 {
		refused, err := ask("k1", "192.0.2.1:99")
		require.NoError(t, err)
		assert.False(t, refused)
	}
	rs, err := m.CollectorRequests(ctx)
	require.NoError(t, err)
	require.Len(t, rs, 1)
	assert.Equal(t, "waiting", rs[0].State)
	_, err = m.CollectorOf(ctx, "k1")
	require.ErrorIs(t, err, metastore.ErrNotFound)

	require.NoError(t, m.RefuseCollector(ctx, "k1"))
	refused, err := ask("k1", "192.0.2.1:99")
	require.NoError(t, err)
	assert.True(t, refused)

	// Accepting is still possible for somebody who refused by mistake.
	set := &metastore.CollectorSettings{ID: "fra-1", Location: "Frankfurt", ASN: 64500, RouterID: "192.0.2.10", Listen: []string{}, BGPPort: 179}
	require.NoError(t, m.AcceptCollector(ctx, "k1", set, false))
	id, err := m.CollectorOf(ctx, "k1")
	require.NoError(t, err)
	assert.Equal(t, "fra-1", id)
	require.ErrorIs(t, m.RefuseCollector(ctx, "k1"), metastore.ErrNotFound, "too late for that")
	require.ErrorIs(t, m.AcceptCollector(ctx, "nobody", &metastore.CollectorSettings{ID: "x", Listen: []string{}}, false), metastore.ErrNotFound)
	cs, err := m.Collectors(ctx)
	require.NoError(t, err)
	require.Len(t, cs, 1, "a failed attempt leaves nothing behind")
	assert.Equal(t, "k1", cs[0].Fingerprint)

	// Only the key counts, not a certificate with the same name.
	admitted := func(id, key string, want bool) {
		t.Helper()
		ok, err := m.Admitted(ctx, id, key)
		require.NoError(t, err)
		assert.Equal(t, want, ok)
	}
	admitted("fra-1", "k1", true)
	admitted("fra-1", "", false)
	admitted("fra-1", "k2", false)
	admitted("old-1", "", true)
	admitted("old-1", "k1", false)

	// The machine was set up again: a new key takes the name over, on purpose.
	_, err = ask("k2", "192.0.2.1:99")
	require.NoError(t, err)
	require.ErrorIs(t, m.AcceptCollector(ctx, "k2", set, false), metastore.ErrConflict)
	require.NoError(t, m.AcceptCollector(ctx, "k2", set, true))
	admitted("fra-1", "k1", false)
	admitted("fra-1", "k2", true)

	require.NoError(t, m.RevokeCollector(ctx, "fra-1"))
	require.NoError(t, m.RevokeCollector(ctx, "fra-1"), "again, if somebody is not sure")
	require.ErrorIs(t, m.RevokeCollector(ctx, "nobody"), metastore.ErrNotFound)
	admitted("fra-1", "k2", false)
	_, err = m.CollectorOf(ctx, "k2")
	require.ErrorIs(t, err, metastore.ErrRevoked)
	require.ErrorIs(t, m.CollectorOnline(ctx, &metastore.Collector{ID: "fra-1", Joined: true}), metastore.ErrRevoked)
	require.NoError(t, m.RestoreCollector(ctx, "fra-1"))
	require.ErrorIs(t, m.RestoreCollector(ctx, "fra-1"), metastore.ErrNotFound)
	admitted("fra-1", "k2", true)

	require.NoError(t, m.DeleteCollector(ctx, "fra-1"))
	_, err = m.CollectorOf(ctx, "k2")
	require.ErrorIs(t, err, metastore.ErrNotFound, "its key goes with it")
}

// TestAdmittedByPass lets keys in that proved a pass.
func TestAdmittedByPass(t *testing.T) {
	m, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Ranges: []string{}}))
	admit := func(key string) error {
		return m.AdmitCollector(ctx, &metastore.CollectorKey{Fingerprint: key, Name: "kind-1", Location: "Here", RemoteAddr: "192.0.2.1:99"})
	}
	require.NoError(t, admit("k1"))
	id, err := m.CollectorOf(ctx, "k1")
	require.NoError(t, err)
	assert.Equal(t, "kind-1", id)
	set := &metastore.CollectorSettings{ID: "kind-1", Location: "There", ASN: 64500, RouterID: "192.0.2.10", Listen: []string{}, BGPPort: 1179}
	require.NoError(t, m.SaveSettings(ctx, set))
	require.NoError(t, admit("k2"), "its volume was lost")
	got, _, err := m.SettingsOf(ctx, "kind-1")
	require.NoError(t, err)
	assert.Equal(t, *set, got, "it keeps its settings")
	_, err = m.CollectorOf(ctx, "k1")
	require.ErrorIs(t, err, metastore.ErrNotFound)
	require.NoError(t, m.RevokeCollector(ctx, "kind-1"))
	require.ErrorIs(t, admit("k3"), metastore.ErrRevoked)

	// Whoever got hold of the pass does not come back, whatever happens to the name.
	require.NoError(t, m.RestoreCollector(ctx, "kind-1"))
	_, err = m.CollectorOf(ctx, "k2")
	require.NoError(t, err, "its own key works again")
	require.ErrorIs(t, admit("k3"), metastore.ErrPassRevoked, "restored")
	require.NoError(t, m.DeleteCollector(ctx, "kind-1"))
	require.ErrorIs(t, admit("k3"), metastore.ErrPassRevoked, "removed")
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Enabled: true, Ranges: []string{}}))
	_, err = m.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: "k4", Name: "kind-1", RemoteAddr: "192.0.2.1:99"})
	require.NoError(t, err)
	require.NoError(t, m.AcceptCollector(ctx, "k4", set, false))
	require.ErrorIs(t, admit("k3"), metastore.ErrPassRevoked, "replaced by an administrator")
	keys, err := m.AcceptedKeys(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"k4"}, keys)

	_, err = m.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: "k5", Name: "kind-2", RemoteAddr: "192.0.2.1:99"})
	require.NoError(t, err)
	require.NoError(t, m.RefuseCollector(ctx, "k5"))
	require.ErrorIs(t, m.AdmitCollector(ctx, &metastore.CollectorKey{Fingerprint: "k5", Name: "kind-2", RemoteAddr: "192.0.2.1:99"}), metastore.ErrPassRevoked, "a key that was denied")
}

func TestStrangersCannotFillTheList(t *testing.T) {
	m, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Enabled: true, Ranges: []string{}}))
	n := 0
	ask := func(from string) error {
		n++
		_, err := m.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: fmt.Sprint("k", n), RemoteAddr: from})
		return err
	}
	for i := range 20 {
		require.NoError(t, ask(fmt.Sprintf("[2001:db8:0:1::%x]:99", i)))
	}
	require.ErrorIs(t, ask("[2001:db8:0:1::ffff]:99"), metastore.ErrTooMany, "one network")
	for i := range 180 {
		require.NoError(t, ask(fmt.Sprintf("192.0.2.%d:99", i)))
	}
	require.ErrorIs(t, ask("198.51.100.1:99"), metastore.ErrTooMany, "all of them")
}

func TestServersShareOneKey(t *testing.T) {
	m, ctx := testdb.Meta(t), t.Context()
	a, err := m.ServerKey(ctx, []byte("a"), "fa")
	require.NoError(t, err)
	b, err := m.ServerKey(ctx, []byte("b"), "fb")
	require.NoError(t, err)
	assert.Equal(t, a, b)
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Ranges: []string{}}))
	j, err := m.Joining(ctx)
	require.NoError(t, err)
	assert.Equal(t, "fa", j.Fingerprint)
}

// TestRefusedAndWaiting keeps those who were refused from using up the places
// of those who wait, and forgets who may not wait any more.
func TestRefusedAndWaiting(t *testing.T) {
	m, ctx := testdb.Meta(t), t.Context()
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Enabled: true, Ranges: []string{}}))
	ask := func(i int) error {
		_, err := m.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: fmt.Sprint("k", i), RemoteAddr: "192.0.2.1:99"})
		return err
	}
	for i := range 210 {
		require.NoError(t, ask(i))
		require.NoError(t, m.RefuseCollector(ctx, fmt.Sprint("k", i)))
	}
	rs, err := m.CollectorRequests(ctx)
	require.NoError(t, err)
	assert.Len(t, rs, 200, "not for ever")
	require.NoError(t, ask(300))
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Enabled: true, Ranges: []string{"198.51.100.0/24"}}))
	rs, err = m.CollectorRequests(ctx)
	require.NoError(t, err)
	assert.Len(t, rs, 200)
	for _, r := range rs {
		assert.Equal(t, "refused", r.State)
	}
}

// TestPurges follows the withdrawal of all routes of a collector.
func TestPurges(t *testing.T) {
	m, ctx := testdb.Meta(t), t.Context()
	online := func(id, stream string, boot time.Time) error {
		return m.CollectorOnline(ctx, &metastore.Collector{ID: id, Stream: stream, BootID: boot.UnixNano()})
	}
	due := func() []metastore.Purge {
		t.Helper()
		ps, err := m.StartPurges(ctx)
		require.NoError(t, err)
		return ps
	}
	began := time.Now()
	require.NoError(t, online("a", "s1", began))
	require.NoError(t, online("b", "s2", began))
	for _, c := range []string{"a", "b"} {
		require.NoError(t, m.PeerUp(ctx, &metastore.Peer{Collector: c, ID: "both", Router: "192.0.2.1", Families: []string{}, Since: began, SessionID: 1}))
	}
	require.NoError(t, m.PeerUp(ctx, &metastore.Peer{Collector: "a", ID: "own", Router: "192.0.2.2", Address: "192.0.2.2", Families: []string{}, Since: began, SessionID: 1}))
	require.NoError(t, m.RevokeCollector(ctx, "a"))
	require.ErrorIs(t, online("a", "s3", time.Now()), metastore.ErrRevoked)
	ps, err := m.Peers(ctx)
	require.NoError(t, err)
	require.Len(t, ps, 1, "that these are down is no news")
	assert.Equal(t, "b", ps[0].Collector)
	assert.Empty(t, due(), "something may still arrive")
	require.NoError(t, m.CollectorOffline(ctx, "a", "s1"))
	first := due()
	require.Len(t, first, 1)
	assert.Equal(t, []string{"both"}, first[0].Covered)
	assert.False(t, first[0].Last)
	require.NoError(t, m.RestoreCollector(ctx, "a"))
	require.ErrorIs(t, online("a", "s4", began), metastore.ErrStale, "it would send changes only")
	require.ErrorIs(t, online("a", "s4", time.Now()), metastore.ErrPurging)
	require.Len(t, due(), 1, "a server that died in between leaves it to another")

	// Asked for once more before the first is done.
	require.NoError(t, m.RevokeCollector(ctx, "a"))
	require.NoError(t, m.PurgeDone(ctx, &first[0]))
	again := due()
	require.Len(t, again, 1)
	require.NoError(t, m.PurgeDone(ctx, &again[0]))
	assert.Empty(t, due())
	require.NoError(t, m.RestoreCollector(ctx, "a"))
	require.NoError(t, online("a", "s5", time.Now()))

	// Whoever had a certificate is remembered, also with a key.
	require.NoError(t, m.SetJoining(ctx, &metastore.Joining{Enabled: true, Ranges: []string{}}))
	_, err = m.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: "k", RemoteAddr: "192.0.2.1:9"})
	require.NoError(t, err)
	require.NoError(t, m.AcceptCollector(ctx, "k", &metastore.CollectorSettings{ID: "a", Listen: []string{}, BGPPort: 179}, true))
	require.ErrorIs(t, online("a", "s6", time.Now()), metastore.ErrRevoked, "its certificate does not count any more")
	cs, err := m.Collectors(ctx)
	require.NoError(t, err)
	assert.True(t, cs[0].Joined && cs[0].Certified)
}
