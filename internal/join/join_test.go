package join_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/pki"
)

func TestReadCleansWhatStrangersSay(t *testing.T) {
	r, err := join.Read(strings.NewReader(`{"name":"../Up","location":"  Frank\u001b[31mfurt\n","version":"` + strings.Repeat("v", 300) + `"}`))
	require.NoError(t, err)
	assert.Empty(t, r.Name, "not a name that a collector can have")
	assert.Equal(t, "Frank[31mfurt", r.Location)
	assert.Len(t, r.Version, 50)
	_, err = join.Read(strings.NewReader(`{"name":"` + strings.Repeat("a", 10000) + `"}`))
	require.Error(t, err, "too long")
	_, err = join.Read(strings.NewReader("GET / HTTP/1.1"))
	require.Error(t, err)
}

func TestAsk(t *testing.T) {
	server, err := pki.NewIdentity()
	require.NoError(t, err)
	me, err := pki.NewIdentity()
	require.NoError(t, err)
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	answers, proofs := make(chan string, 1), make(chan string, 10)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			tc := tls.Server(c, pki.Server(func() *pki.Identity { return server }, nil))
			if r, err := join.Read(tc); err == nil && r.Name == "fra-1" {
				proofs <- r.Proof
				_, _ = tc.Write([]byte(<-answers))
			}
			_ = tc.Close()
		}
	}()
	ask := func(answer, key string) (*join.Answer, error) {
		answers <- answer
		defer func() {
			select {
			case <-answers:
			default:
			}
		}()
		return join.Ask(t.Context(), l.Addr().String(), me, key, "a pass", &join.Request{Name: "fra-1"})
	}
	a, err := ask(`{"state":"accepted","id":"fra-1"}`, server.Fingerprint)
	require.NoError(t, err)
	assert.Equal(t, "fra-1", a.ID)
	assert.Equal(t, join.Prove("a pass", "fra-1", me.Fingerprint, server.Fingerprint), <-proofs)
	a, err = ask(`{"state":"waiting"}`, "")
	require.NoError(t, err, "a server that it does not know yet")
	assert.Equal(t, server.Fingerprint, a.Server)
	_, err = ask(`{"state":"accepted","id":"fra-1"}`, "")
	require.ErrorIs(t, err, join.ErrUnproven, "a stranger says yes")
	_, err = ask(`{"state":"accepted","id":"fra-1","proof":"`+join.Prove("a pass", "fra-1", me.Fingerprint, server.Fingerprint)+`"}`, "")
	require.ErrorIs(t, err, join.ErrUnproven, "it sends back what it got")
	_, err = ask(`{"state":"accepted","id":"fra-1","proof":"`+join.Welcome("a pass", "fra-1", me.Fingerprint, server.Fingerprint)+`"}`, "")
	require.NoError(t, err)
	_, err = ask(`{"state":"accepted","id":"../x"}`, server.Fingerprint)
	require.ErrorContains(t, err, "no name")
	_, err = ask(`nonsense`, server.Fingerprint)
	require.Error(t, err)
	_, err = ask(`{"state":"accepted","id":"fra-1"}`, me.Fingerprint)
	require.ErrorIs(t, err, pki.ErrWrongServer)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = join.Ask(ctx, l.Addr().String(), me, server.Fingerprint, "", &join.Request{})
	require.Error(t, err)
	var b bytes.Buffer
	require.NoError(t, join.Write(&b, &join.Answer{State: join.Waiting}))
	assert.JSONEq(t, `{"state":"waiting"}`, b.String())
}

func TestProof(t *testing.T) {
	proof := join.Prove("pass", "a", "me", "server")
	assert.True(t, join.Proven(proof, "pass", "a", "me", "server"))
	for _, other := range [][4]string{{"x", "a", "me", "server"}, {"pass", "b", "me", "server"}, {"pass", "a", "you", "server"}, {"pass", "a", "me", "another"}, {"", "a", "me", "server"}} {
		assert.False(t, join.Proven(proof, other[0], other[1], other[2], other[3]), other)
	}
	assert.False(t, join.Proven("", "", "a", "me", "server"), "no pass is no proof")
}
