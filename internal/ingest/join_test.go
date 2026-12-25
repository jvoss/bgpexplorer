package ingest_test

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

func (s *stack) serverKey() string {
	s.t.Helper()
	id, err := ingest.ServerIdentity(s.t.Context(), s.meta, s.box)
	require.NoError(s.t, err)
	return id.Fingerprint
}

// joiner runs a collector that has nothing but the address and key of the server.
func (s *stack) joiner(dir, name, code string) (*collector.Service, func()) {
	s.t.Helper()
	env := map[string]string{"BGPX_SERVER": s.addr, "BGPX_SERVER_KEY": s.serverKey(), "BGPX_COLLECTOR_NAME": name, "BGPX_JOIN_CODE": code,
		"BGPX_DATA_DIR": dir, "BGPX_METRICS_LISTEN": "127.0.0.1:0"}
	cfg, err := collector.FromEnv(func(k string) string { return env[k] })
	require.NoError(s.t, err)
	c, err := collector.NewService(cfg, slog.New(slog.DiscardHandler))
	require.NoError(s.t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		assert.NoError(s.t, <-done)
	})
	s.t.Cleanup(stop)
	return c, stop
}

func (s *stack) allow() {
	s.t.Helper()
	require.NoError(s.t, s.meta.SetJoining(s.t.Context(), &metastore.Joining{Enabled: true, Ranges: []string{}}))
}

func (s *stack) known(id string) *metastore.Collector {
	s.t.Helper()
	cs, err := s.meta.Collectors(s.t.Context())
	require.NoError(s.t, err)
	if i := slices.IndexFunc(cs, func(c metastore.Collector) bool { return c.ID == id }); i >= 0 {
		return &cs[i]
	}
	return &metastore.Collector{}
}

func (s *stack) accepts() {
	s.t.Helper()
	_, err := s.meta.SaveNeighbors(s.t.Context(), []metastore.Neighbor{{Protocol: "bgp", Name: "rr1", Address: "127.0.0.71", ASN: 65000, Enabled: true,
		Collectors: []string{}, Families: []string{}, Addresses: []string{}}}, false)
	require.NoError(s.t, err)
}

// TestCollectorJoins follows a collector from its first request until it is
// removed, with a real router behind it.
func TestCollectorJoins(t *testing.T) {
	s := newStack(t)
	ctx := t.Context()
	s.allow()
	s.accepts()
	dir := t.TempDir()
	c, stop := s.joiner(dir, "fra-1", "")

	var asks []metastore.CollectorKey
	testbgp.Eventually(t, "a request", func() bool { asks, _ = s.meta.CollectorRequests(ctx); return len(asks) == 1 })
	assert.Equal(t, c.Fingerprint(), asks[0].Fingerprint, "what the administrator compares")
	assert.Equal(t, "fra-1", asks[0].Name)
	assert.Empty(t, s.known("fra-1").ID, "it is nobody until then")

	port := freePort(t)
	set := &metastore.CollectorSettings{ID: "fra-1", Location: "Frankfurt", ASN: 65000, RouterID: "10.0.0.254", Listen: []string{"127.0.0.1"}, BGPPort: port}
	require.NoError(t, s.meta.AcceptCollector(ctx, c.Fingerprint(), set, false))
	testbgp.Eventually(t, "its settings are in use", func() bool { x := s.known("fra-1"); return x.Connected && x.ConfigState == "applied" })
	assert.Equal(t, "Frankfurt", s.known("fra-1").Location)

	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	r := s.router(addr)
	r.Announce(bgp.RF_IPv4_UC, v4("10.1.0.0/16"), "10.0.0.1", testbgp.Path(65001)...)
	testbgp.Eventually(t, "a route", func() bool { return len(s.live()) == 1 })

	// Another place is no reason to end sessions. Another port is.
	session := s.peer().SessionID
	set.Location = "Munich"
	require.NoError(t, s.meta.SaveSettings(ctx, set))
	testbgp.Eventually(t, "the new place", func() bool { return s.known("fra-1").ConfigState == "applied" })
	assert.Equal(t, session, s.peer().SessionID)

	// It is cut off at once, its routes go, and the router is let go.
	require.NoError(t, s.meta.RevokeCollector(ctx, "fra-1"))
	testbgp.Eventually(t, "no route", func() bool { return len(s.live()) == 0 && !s.peer().Up })
	testbgp.Eventually(t, "nobody listens", func() bool {
		d := net.Dialer{Timeout: time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr.String())
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})
	assert.NoFileExists(t, filepath.Join(dir, "managed.pb"), "it keeps no passwords")
	assert.False(t, s.known("fra-1").Connected)
	asks, err := s.meta.CollectorRequests(ctx)
	require.NoError(t, err)
	assert.Empty(t, asks, "it does not ask again")
	stop()

	// It comes back with everything after its access was given back.
	require.NoError(t, s.meta.RestoreCollector(ctx, "fra-1"))
	_, stop = s.joiner(dir, "fra-1", "")
	testbgp.Eventually(t, "the route again", func() bool { return len(s.live()) == 1 })

	// While the server is away, it starts with what it knows.
	stop()
	s.srv.Stop()
	_, stop = s.joiner(dir, "", "")
	testbgp.Eventually(t, "it listens", func() bool {
		d := net.Dialer{Timeout: time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr.String())
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	s.listen(s.addr)
	testbgp.Eventually(t, "it is back", func() bool { return s.known("fra-1").Connected })

	// Removed, it is a stranger again.
	require.NoError(t, s.meta.DeleteCollector(ctx, "fra-1"))
	testbgp.Eventually(t, "a new request", func() bool { asks, _ = s.meta.CollectorRequests(ctx); return len(asks) == 1 })
	assert.Empty(t, s.known("fra-1").ID)
	testbgp.Eventually(t, "no route is left", func() bool { return len(s.live()) == 0 })
	stop()
}

func TestCodeLetsOneCollectorIn(t *testing.T) {
	s := newStack(t)
	ctx := t.Context()
	set := metastore.CollectorSettings{ID: "nyc-1", Listen: []string{"127.0.0.1"}, BGPPort: 179, BMPPort: freePort(t)}
	require.NoError(t, s.meta.AddCollectorCode(ctx, ingest.HashCode("SECRET"), &metastore.CollectorCode{Settings: set, CreatedBy: "ada", ExpiresAt: time.Now().Add(time.Hour)}))
	c, _ := s.joiner(t.TempDir(), "whatever", "SECRET")
	testbgp.Eventually(t, "it is in", func() bool { return s.known("nyc-1").Connected })
	assert.Equal(t, c.Fingerprint(), s.known("nyc-1").Fingerprint)
	log, err := s.meta.AuditLog(ctx, "", "collector.accept", 0, 10)
	require.NoError(t, err)
	require.Len(t, log, 1)
	assert.Equal(t, "one-time code", log[0].Actor)

	// Nobody may ask without a code, and this one is used.
	ask := func(code string) *join.Answer {
		id, err := pki.NewIdentity()
		require.NoError(t, err)
		a, err := join.Ask(ctx, s.addr, id, s.serverKey(), &join.Request{Name: "x", Code: code})
		require.NoError(t, err)
		return a
	}
	a := ask("SECRET")
	assert.Equal(t, join.Closed, a.State)
	assert.Contains(t, a.Message, "was used")
	s.allow()
	assert.Equal(t, join.Waiting, ask("SECRET").State)
	// The name was taken in the meantime.
	require.NoError(t, s.meta.AddCollectorCode(ctx, ingest.HashCode("LATE"), &metastore.CollectorCode{Settings: metastore.CollectorSettings{ID: "sin-1", Listen: []string{}}, ExpiresAt: time.Now().Add(time.Hour)}))
	require.NoError(t, s.meta.CollectorOnline(ctx, &metastore.Collector{ID: "sin-1"}))
	a = ask("LATE")
	assert.Equal(t, join.Waiting, a.State)
	assert.Contains(t, a.Message, "another collector")
}

// TestStrangersStayOutside checks what somebody can do who was not accepted.
func TestStrangersStayOutside(t *testing.T) {
	s := newStack(t)
	s.allow()
	id, err := pki.NewIdentity()
	require.NoError(t, err)
	stream := func(creds credentials.TransportCredentials, name string) error {
		conn, err := grpc.NewClient(s.addr, grpc.WithTransportCredentials(creds))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		st, err := pb.NewCollectorServiceClient(conn).Stream(ctx)
		if err == nil {
			_ = st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Hello{Hello: &pb.Hello{CollectorId: name, BootId: 1}}})
			_, err = st.Recv()
		}
		return err
	}
	testbgp.Eventually(t, "the server has its key", func() bool {
		_, err := join.Ask(t.Context(), s.addr, id, s.serverKey(), &join.Request{Name: "fra-1"})
		return err == nil
	})
	mine := credentials.NewTLS(id.Client(s.serverKey(), pki.ProtoKey))
	require.Error(t, stream(mine, "fra-1"), "waiting is not accepted")

	require.NoError(t, s.meta.AcceptCollector(t.Context(), id.Fingerprint, &metastore.CollectorSettings{ID: "fra-1", Listen: []string{}, BGPPort: 179}, false))
	require.NoError(t, stream(mine, "fra-1"))
	assert.Equal(t, codes.PermissionDenied, status.Code(stream(mine, "edge-1")), "it cannot speak for another one")

	// A certificate with the name of a collector that has a key.
	require.NoError(t, pki.Issue(s.pki, "fra-1", nil))
	tc, err := pki.ClientTLS(s.file("ca.crt"), s.file("fra-1.crt"), s.file("fra-1.key"), "")
	require.NoError(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(stream(credentials.NewTLS(tc), "fra-1")))

	// Whoever does not speak the protocol gets nothing.
	conn, err := tls.Dial("tcp", s.addr, id.Client(s.serverKey(), pki.ProtoJoin))
	require.NoError(t, err)
	_, _ = conn.Write([]byte(strings.Repeat("A", 100000)))
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := conn.Read(make([]byte, 10))
	assert.Zero(t, n)
	require.Error(t, err)
}

// TestRevokedCertificate cuts off a collector that has a certificate.
func TestRevokedCertificate(t *testing.T) {
	s := newStack(t)
	port := freePort(t)
	path := filepath.Join(t.TempDir(), "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte(strings.NewReplacer("ADDR", s.addr, "PKI", s.pki, "DIR", t.TempDir(), "PORT", strconv.Itoa(port)).Replace(`
id: edge-1
server: {address: "ADDR", ca: PKI/ca.crt, cert: PKI/edge-1.crt, key: PKI/edge-1.key}
spool: {dir: DIR}
bgp: {asn: 65000, router_id: 10.0.0.254, listen: ["127.0.0.1:PORT"], neighbors: [{name: rr1, address: 127.0.0.71, asn: 65000}]}
`)), 0o600))
	cfg, err := collector.LoadConfig(path)
	require.NoError(t, err)
	c, err := collector.NewService(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Empty(t, c.Fingerprint())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	r := s.router(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	r.Announce(bgp.RF_IPv4_UC, v4("10.1.0.0/16"), "10.0.0.1", testbgp.Path(65001)...)
	testbgp.Eventually(t, "a route", func() bool { return len(s.live()) == 1 })
	require.NoError(t, c.Reload(cfg))
	require.NoError(t, s.meta.RevokeCollector(ctx, "edge-1"))
	testbgp.Eventually(t, "no route", func() bool { return len(s.live()) == 0 && !s.known("edge-1").Connected })
	require.NoError(t, s.meta.RestoreCollector(ctx, "edge-1"))
	testbgp.Eventually(t, "the route again", func() bool { return len(s.live()) == 1 })
	cancel()
	require.NoError(t, <-done)
}

// TestTakenPort shows the problem on the site, and goes on when it is solved.
func TestTakenPort(t *testing.T) {
	s := newStack(t)
	ctx := t.Context()
	lc := net.ListenConfig{}
	taken, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	port := taken.Addr().(*net.TCPAddr).Port
	set := metastore.CollectorSettings{ID: "nyc-1", ASN: 65000, RouterID: "10.0.0.254", Listen: []string{"127.0.0.1"}, BGPPort: port, BMPPort: port}
	require.NoError(t, s.meta.AddCollectorCode(ctx, ingest.HashCode("C"), &metastore.CollectorCode{Settings: set, ExpiresAt: time.Now().Add(time.Hour)}))
	s.joiner(t.TempDir(), "", "C")
	testbgp.Eventually(t, "the problem", func() bool {
		x := s.known("nyc-1")
		return x.ConfigState == "problem" && strings.Contains(x.Problem, "keeps trying")
	})
	_ = taken.Close()
	set.BMPPort = 0
	testbgp.Eventually(t, "one of the two has the port", func() bool {
		return strings.Count(s.known("nyc-1").Problem, "keeps trying") == 1
	})
	require.NoError(t, s.meta.SaveSettings(ctx, &set))
	testbgp.Eventually(t, "no problem", func() bool { x := s.known("nyc-1"); return x.Problem == "" && x.ConfigState == "applied" })
}

// TestStrangersCannotLockOthersOut holds every place for requests, while a
// collector that was accepted wants to come back.
func TestStrangersCannotLockOthersOut(t *testing.T) {
	s := newStack(t)
	s.allow()
	mine, err := pki.NewIdentity()
	require.NoError(t, err)
	ask := func() join.State {
		a, err := join.Ask(t.Context(), s.addr, mine, s.serverKey(), &join.Request{Name: "fra-1"})
		if err != nil {
			return ""
		}
		return a.State
	}
	testbgp.Eventually(t, "a request", func() bool { return ask() == join.Waiting })
	require.NoError(t, s.meta.AcceptCollector(t.Context(), mine.Fingerprint, &metastore.CollectorSettings{ID: "fra-1", Listen: []string{}, BGPPort: 179}, false))
	stranger, err := pki.NewIdentity()
	require.NoError(t, err)
	for range 70 {
		d := tls.Dialer{Config: stranger.Client(s.serverKey(), pki.ProtoJoin)}
		conn, err := d.DialContext(t.Context(), "tcp", s.addr)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
	}
	assert.Equal(t, join.Accepted, ask())
}
