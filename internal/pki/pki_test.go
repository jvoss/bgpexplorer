package pki_test

import (
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/pki"
)

// handshake connects over loopback and returns the name the server saw. With
// TLS 1.3 the client learns of a refusal only when it reads.
func handshake(t *testing.T, server, client *tls.Config) (string, error) {
	t.Helper()
	l, err := tls.Listen("tcp", "127.0.0.1:0", server)
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	go func() {
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", l.Addr().String(), client)
		if err == nil {
			_, _ = c.Read(make([]byte, 1))
			_ = c.Close()
		}
	}()
	c, err := l.Accept()
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	s := c.(*tls.Conn)
	if err := s.HandshakeContext(t.Context()); err != nil {
		return "", err
	}
	return s.ConnectionState().PeerCertificates[0].Subject.CommonName, nil
}

func TestMutualTLS(t *testing.T) {
	dir := t.TempDir()
	path := func(n string) string { return filepath.Join(dir, n) }
	require.NoError(t, pki.InitCA(dir))
	require.Error(t, pki.InitCA(dir), "an existing CA must not be replaced")
	require.NoError(t, pki.Issue(dir, "server", []string{"localhost", "127.0.0.1"}))
	require.NoError(t, pki.Issue(dir, "col-1", nil))

	info, err := os.Stat(path("col-1.key"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	srv, err := pki.ServerTLS(path("ca.crt"), path("server.crt"), path("server.key"))
	require.NoError(t, err)
	cl, err := pki.ClientTLS(path("ca.crt"), path("col-1.crt"), path("col-1.key"), "localhost")
	require.NoError(t, err)
	cn, err := handshake(t, srv, cl)
	require.NoError(t, err)
	assert.Equal(t, "col-1", cn)

	// A certificate from another CA is refused.
	other := t.TempDir()
	require.NoError(t, pki.InitCA(other))
	require.NoError(t, pki.Issue(other, "col-1", nil))
	rogue, err := pki.ClientTLS(path("ca.crt"), filepath.Join(other, "col-1.crt"), filepath.Join(other, "col-1.key"), "localhost")
	require.NoError(t, err)
	_, err = handshake(t, srv, rogue)
	require.Error(t, err)

	// A server certificate cannot act as a collector.
	asClient, err := pki.ClientTLS(path("ca.crt"), path("server.crt"), path("server.key"), "localhost")
	require.NoError(t, err)
	_, err = handshake(t, srv, asClient)
	require.Error(t, err)
}

func TestErrors(t *testing.T) {
	dir := t.TempDir()
	require.Error(t, pki.Issue(dir, "x", nil), "no CA yet")
	require.NoError(t, pki.InitCA(dir))
	for _, name := range []string{"", "ca", "../x", ".hidden"} {
		require.Error(t, pki.Issue(dir, name, nil), name)
	}
	_, err := pki.ServerTLS(filepath.Join(dir, "none"), "", "")
	require.Error(t, err)
	_, err = pki.ServerTLS(filepath.Join(dir, "ca.key"), "", "")
	require.Error(t, err, "a key is not a CA certificate")
	_, err = pki.ClientTLS(filepath.Join(dir, "ca.crt"), "none", "none", "")
	require.Error(t, err)
}

func TestRenewedCertificate(t *testing.T) {
	dir := t.TempDir()
	path := func(n string) string { return filepath.Join(dir, n) }
	require.NoError(t, pki.InitCA(dir))
	require.NoError(t, pki.Issue(dir, "server", []string{"localhost"}))
	require.NoError(t, pki.Issue(dir, "col-1", nil))
	// Times of files are coarse. A renewal comes much later than this test.
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(path("server.crt"), old, old))
	require.NoError(t, os.Chtimes(path("server.key"), old, old))
	srv, err := pki.ServerTLS(path("ca.crt"), path("server.crt"), path("server.key"))
	require.NoError(t, err)
	k, err := pki.NewKeyPair(path("server.crt"), path("server.key"))
	require.NoError(t, err)
	first := k.Current()
	assert.Same(t, first, k.Current())

	require.NoError(t, os.WriteFile(path("server.key"), []byte("half written"), 0o600))
	assert.Same(t, first, k.Current(), "a broken file does not end the service")
	require.NoError(t, os.Remove(path("server.key")))
	require.NoError(t, os.Remove(path("server.crt")))
	assert.Same(t, first, k.Current())
	require.NoError(t, pki.Issue(dir, "server", []string{"localhost"}))
	second := k.Current()
	assert.NotEqual(t, first.Certificate, second.Certificate, "used without a restart")
	got, err := srv.GetCertificate(nil)
	require.NoError(t, err)
	assert.Equal(t, second.Certificate, got.Certificate, "by a running server too")
}
