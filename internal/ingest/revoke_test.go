package ingest_test

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

// letIn approves the collector that keeps its data in a directory before it starts.
func (s *stack) letIn(dir string, set *metastore.CollectorSettings) {
	s.t.Helper()
	path := filepath.Join(dir, "identity.key")
	b, err := os.ReadFile(path)
	if err != nil {
		id, err := pki.NewIdentity()
		require.NoError(s.t, err)
		b = id.PEM()
		require.NoError(s.t, os.WriteFile(path, b, 0o600))
	}
	id, err := pki.ParseIdentity(b)
	require.NoError(s.t, err)
	s.approve(id.Fingerprint, set)
}

func (s *stack) approve(key string, set *metastore.CollectorSettings) {
	s.t.Helper()
	_, err := s.meta.AskToJoin(s.t.Context(), &metastore.CollectorKey{Fingerprint: key, RemoteAddr: "127.0.0.1:1"})
	require.NoError(s.t, err)
	require.NoError(s.t, s.meta.AcceptCollector(s.t.Context(), key, set, false))
}

func local(id string, port int) *metastore.CollectorSettings {
	return &metastore.CollectorSettings{ID: id, ASN: 65000, RouterID: "10.0.0.254", Listen: []string{"127.0.0.1"}, BGPPort: port}
}

func listens(addr string) bool {
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(context.Background(), "tcp", addr)
	if err == nil {
		_ = conn.Close()
	}
	return err == nil
}

// TestNewPortWithActiveNeighbor changes the port of a collector that itself
// opens a session, and then revokes it.
func TestNewPortWithActiveNeighbor(t *testing.T) {
	s := newStack(t)
	set := local("fra-1", freePort(t))
	dir := t.TempDir()
	s.letIn(dir, set)
	s.joiner(dir, "")
	testbgp.Eventually(t, "it is in", func() bool { return s.known("fra-1").Connected })
	_, err := s.meta.SaveNeighbors(t.Context(), []metastore.Neighbor{{Protocol: "bgp", Name: "rr1", Address: "127.0.0.77", ASN: 65000, Enabled: true, Connect: true,
		Port: freePort(t), Password: s.sealed("secret"), Collectors: []string{}, Families: []string{}, Addresses: []string{}}}, false)
	require.NoError(t, err)
	testbgp.Eventually(t, "it has the neighbor", func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "managed.pb"))
		return strings.Contains(string(b), "127.0.0.77")
	})
	set.BGPPort = freePort(t)
	require.NoError(t, s.meta.SaveSettings(t.Context(), set))
	testbgp.Eventually(t, "the new port", func() bool { return listens(net.JoinHostPort("127.0.0.1", strconv.Itoa(set.BGPPort))) })
	require.NoError(t, s.meta.RevokeCollector(t.Context(), "fra-1"))
	testbgp.Eventually(t, "it forgets the password", func() bool {
		_, err := os.Stat(filepath.Join(dir, "managed.pb"))
		return os.IsNotExist(err)
	})
}

func (s *stack) sealed(text string) []byte {
	s.t.Helper()
	b, err := s.box.SealText(ingest.PasswordPurpose, text)
	require.NoError(s.t, err)
	return b
}

// TestRestoredWhileAway revokes and restores a collector that cannot reach the
// server at that time, and so does not notice.
func TestRestoredWhileAway(t *testing.T) {
	s := newStack(t)
	s.accepts()
	port := freePort(t)
	dir := t.TempDir()
	s.letIn(dir, local("fra-1", port))
	s.joiner(dir, "")
	testbgp.Eventually(t, "it is in", func() bool { return s.known("fra-1").Connected })
	r := s.router(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	r.Announce(bgp.RF_IPv4_UC, v4("10.1.0.0/16"), "10.0.0.1", testbgp.Path(65001)...)
	testbgp.Eventually(t, "a route", func() bool { return len(s.live()) == 1 })
	s.srv.Stop()
	testbgp.Eventually(t, "it is away", func() bool { return !s.known("fra-1").Connected })
	require.NoError(t, s.meta.RevokeCollector(t.Context(), "fra-1"))
	testbgp.Eventually(t, "no route", func() bool { return len(s.live()) == 0 })
	require.NoError(t, s.meta.RestoreCollector(t.Context(), "fra-1"))
	s.listen(s.addr)
	testbgp.Eventually(t, "the route again", func() bool { return len(s.live()) == 1 })
}

// TestNothingStays revokes and removes collectors that do not behave: their
// clock is ahead, they send routes of routers that they never announced, and
// they go on until they are cut off.
func TestNothingStays(t *testing.T) {
	s := newStack(t)
	testbgp.Eventually(t, "the server has its key", func() bool {
		id, _ := pki.NewIdentity()
		_, err := join.Ask(t.Context(), s.addr, id, s.serverKey(), "", &join.Request{})
		return err == nil
	})
	for i, end := range []func(context.Context, string) error{s.meta.RevokeCollector, s.meta.DeleteCollector} {
		id, err := pki.NewIdentity()
		require.NoError(t, err)
		name := "fra-" + strconv.Itoa(i)
		s.approve(id.Fingerprint, local(name, 179))
		a, err := join.Ask(t.Context(), s.addr, id, s.serverKey(), "", &join.Request{})
		require.NoError(t, err)
		require.Equal(t, join.Accepted, a.State)
		conn, err := grpc.NewClient(s.addr, grpc.WithTransportCredentials(credentials.NewTLS(id.Client(s.serverKey(), pki.ProtoKey))))
		require.NoError(t, err)
		st, err := pb.NewCollectorServiceClient(conn).Stream(t.Context())
		require.NoError(t, err)
		boot := uint64(time.Now().UnixNano())
		require.NoError(t, st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Hello{Hello: &pb.Hello{CollectorId: name, BootId: boot}}}))
		stop := make(chan struct{})
		go func() {
			defer close(stop)
			for n := uint64(1); ; n++ {
				b := batch(boot, n, uint64(time.Now().Add(2*time.Minute).UnixNano()))
				if st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: b}}) != nil {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		go func() {
			for {
				if _, err := st.Recv(); err != nil {
					return
				}
			}
		}()
		testbgp.Eventually(t, "routes", func() bool { return len(s.live()) > 5 })
		require.NoError(t, end(t.Context(), name))
		<-stop
		testbgp.Eventually(t, "no route is left", func() bool { return len(s.live()) == 0 })
		time.Sleep(300 * time.Millisecond)
		assert.Empty(t, s.live())
		_ = conn.Close()
	}
}

// TestRouteFromTheFuture hides a time that is far ahead in the middle of a
// batch. It would win against every later change.
func TestRouteFromTheFuture(t *testing.T) {
	b := batch(1, 1, uint64(time.Now().UnixNano()))
	late := batch(1, 1, uint64(time.Now().Add(time.Hour).UnixNano()))
	b.Routes = append(late.Routes, b.Routes...)
	assert.Equal(t, late.Routes[0].Seq, ingest.Newest(b))
	b = batch(1, 1, 5)
	b.Peers[0].SessionId = 9
	assert.Equal(t, uint64(9), ingest.Newest(b))
}

// TestNewNameOnOldVolume lets a machine in under another name than it had.
func TestNewNameOnOldVolume(t *testing.T) {
	s := newStack(t)
	dir := t.TempDir()
	s.letIn(dir, local("old", freePort(t)))
	_, stop := s.joiner(dir, "")
	testbgp.Eventually(t, "it is in", func() bool { return s.known("old").ConfigState == "applied" })
	stop()
	require.NoError(t, s.meta.DeleteCollector(t.Context(), "old"))
	s.letIn(dir, local("new", freePort(t)))
	s.joiner(dir, "")
	testbgp.Eventually(t, "the new name", func() bool { return s.known("new").Connected })
}

// batch holds one new route of a router that was never announced.
func batch(boot, seq, at uint64) *pb.Batch {
	return &pb.Batch{BootId: boot, Seq: seq, Peers: []*pb.Peer{{Id: "nobody", Source: "bgp", Router: "192.0.2.1", RouterName: "ghost", SessionId: 1}},
		Attributes: []*pb.Attributes{{Origin: "igp", NextHop: "192.0.2.1"}},
		Routes: []*pb.Route{{Seq: at, Family: "ipv4-unicast", Nlri: netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(seq >> 8), byte(seq), 0}), 24).String(),
			Addr: []byte{10, byte(seq >> 8), byte(seq), 0}, PrefixLen: 24}}}
}
