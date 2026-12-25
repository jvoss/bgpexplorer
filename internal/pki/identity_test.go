package pki_test

import (
	"crypto/tls"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/pki"
)

func newID(t *testing.T) *pki.Identity {
	t.Helper()
	id, err := pki.NewIdentity()
	require.NoError(t, err)
	return id
}

// meet connects a client to a server and returns what the server saw.
func meet(t *testing.T, server, client *tls.Config) (tls.ConnectionState, error, error) {
	t.Helper()
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	d := net.Dialer{}
	b, err := d.DialContext(t.Context(), "tcp", l.Addr().String())
	require.NoError(t, err)
	a, err := l.Accept()
	require.NoError(t, err)
	defer func() { _, _ = a.Close(), b.Close() }()
	s, c := tls.Server(a, server), tls.Client(b, client)
	res := make(chan error, 1)
	go func() {
		err := s.Handshake()
		if err != nil {
			_ = a.Close()
		}
		res <- err
	}()
	cerr := c.Handshake()
	if cerr != nil {
		_ = b.Close()
	}
	return s.ConnectionState(), <-res, cerr
}

func TestIdentity(t *testing.T) {
	id := newID(t)
	assert.True(t, pki.IsFingerprint(id.Fingerprint), id.Fingerprint)
	assert.False(t, pki.IsFingerprint("SHA256:short"))
	again, err := pki.ParseIdentity(id.PEM())
	require.NoError(t, err)
	assert.Equal(t, id.Fingerprint, again.Fingerprint, "a restart does not change who it is")
	assert.NotEqual(t, id.Fingerprint, newID(t).Fingerprint)
	for _, bad := range []string{"", "text", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"} {
		_, err := pki.ParseIdentity([]byte(bad))
		assert.Error(t, err)
	}
}

func TestKeysProveBothSides(t *testing.T) {
	server, client := newID(t), newID(t)
	conf := pki.Server(func() *pki.Identity { return server }, nil)
	for _, proto := range []string{pki.ProtoJoin, pki.ProtoKey} {
		offered := []string{proto}
		if proto == pki.ProtoKey {
			offered = append(offered, "h2")
		}
		st, serr, cerr := meet(t, conf, client.Client(server.Fingerprint, offered...))
		require.NoError(t, serr)
		require.NoError(t, cerr)
		require.Len(t, st.PeerCertificates, 1)
		assert.Equal(t, client.Fingerprint, pki.Fingerprint(st.PeerCertificates[0]))
		assert.Empty(t, st.VerifiedChains, "nobody vouches for it but the key itself")
	}

	_, _, cerr := meet(t, conf, client.Client(newID(t).Fingerprint, pki.ProtoJoin))
	require.ErrorIs(t, cerr, pki.ErrWrongServer, "somebody in between has another key")

	bare := client.Client(server.Fingerprint, pki.ProtoJoin)
	bare.Certificates = nil
	_, serr, _ := meet(t, conf, bare)
	require.Error(t, serr, "a collector has to show a key")

	_, serr, _ = meet(t, pki.Server(func() *pki.Identity { return nil }, nil), client.Client(server.Fingerprint, pki.ProtoJoin))
	require.Error(t, serr, "the server has no key yet")
	_, serr, _ = meet(t, conf, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS13})
	require.Error(t, serr, "without an authority there are no other collectors")
}

func TestCertificatesAndKeysSideBySide(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, pki.InitCA(dir))
	require.NoError(t, pki.Issue(dir, "server", []string{"localhost"}))
	require.NoError(t, pki.Issue(dir, "edge-1", nil))
	auth, err := pki.ServerTLS(dir+"/ca.crt", dir+"/server.crt", dir+"/server.key")
	require.NoError(t, err)
	server := newID(t)
	conf := pki.Server(func() *pki.Identity { return server }, auth)
	old, err := pki.ClientTLS(dir+"/ca.crt", dir+"/edge-1.crt", dir+"/edge-1.key", "localhost")
	require.NoError(t, err)
	old.NextProtos = []string{"h2"}
	st, serr, cerr := meet(t, conf, old)
	require.NoError(t, serr)
	require.NoError(t, cerr)
	assert.NotEmpty(t, st.VerifiedChains)

	// A key of one's own is no certificate of the authority.
	stranger := newID(t).Client(server.Fingerprint, "h2")
	stranger.VerifyConnection = nil
	_, serr, _ = meet(t, conf, stranger)
	assert.Error(t, serr)
}
