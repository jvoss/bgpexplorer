package collector_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/speaker"
	"github.com/jvoss/bgpexplorer/internal/testbgp"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type sink struct{ batches []*pb.Batch }

func (s *sink) Put(b *pb.Batch) error { s.batches = append(s.batches, b); return nil }

func (*sink) Pending() int { return 0 }

func (*sink) Took() time.Duration { return 0 }

func (s *sink) routes() (rs []*pb.Route) {
	for _, b := range s.batches {
		rs = append(rs, b.GetRoutes()...)
	}
	return rs
}

func peer() *pb.Peer { return &pb.Peer{Id: "p1", RouterName: "rr1", SessionId: 1} }

func nlri(n string) []*pb.Route { return []*pb.Route{{Family: "ipv4-unicast", Nlri: n}} }

func withdraw(n string) []*pb.Route {
	return []*pb.Route{{Family: "ipv4-unicast", Nlri: n, Withdrawn: true}}
}

func TestPipelineKeepsOnlyChanges(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	pr := peer()
	p.PeerUp(pr)
	a, b := &pb.Attributes{Hash: 1, NextHop: "10.0.0.1"}, &pb.Attributes{Hash: 2, NextHop: "10.0.0.2"}
	require.NoError(t, p.Update(pr, a, nlri("10.0.0.0/24")))
	require.NoError(t, p.Update(pr, a, nlri("10.0.0.0/24"))) // A refresh changes nothing.
	require.NoError(t, p.Update(pr, b, nlri("10.0.0.0/24")))
	require.NoError(t, p.Update(pr, nil, withdraw("10.9.0.0/24"))) // Never announced.
	require.NoError(t, p.Update(pr, nil, withdraw("10.0.0.0/24")))
	require.NoError(t, p.Update(pr, a, nlri("10.0.0.0/24")))
	p.EndOfRib(pr, "ipv4-unicast")
	p.Flush()
	rs := s.routes()
	require.Len(t, rs, 4)
	for i := 1; i < len(rs); i++ {
		assert.Greater(t, rs[i].GetSeq(), rs[i-1].GetSeq())
	}
	p.Mute()
	p.PeerDown(pr, "teardown", speaker.Gone)
	_ = p.Update(pr, a, nlri("10.1.0.0/24"))
	p.Flush()
	assert.Len(t, s.routes(), 4, "nothing is recorded after muting")
}

func TestPipelineLimitsPrefixes(t *testing.T) {
	p := collector.NewPipeline(&sink{}, 7, 2, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	pr := peer()
	p.PeerUp(pr)
	a := &pb.Attributes{Hash: 1}
	require.NoError(t, p.Update(pr, a, nlri("10.0.0.0/24")))
	require.NoError(t, p.Update(pr, a, nlri("10.0.1.0/24")))
	assert.Error(t, p.Update(pr, a, nlri("10.0.2.0/24")))
}

func openSpool(t *testing.T, dir string, limit int64) *collector.Spool {
	t.Helper()
	s, err := collector.OpenSpool(dir, limit, collector.NewMetrics(prometheus.NewRegistry()))
	require.NoError(t, err)
	return s
}

func batch(boot, seq uint64) *pb.Batch {
	return &pb.Batch{BootId: boot, Seq: seq, Routes: nlri(strings.Repeat("x", 100))}
}

func TestSpoolSurvivesRestartAndDamage(t *testing.T) {
	dir := t.TempDir()
	s := openSpool(t, dir, 1<<20)
	for i := range uint64(4) {
		require.NoError(t, s.Put(batch(1, i+1)))
	}
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, files, 4)
	require.NoError(t, os.WriteFile(filepath.Join(dir, files[0].Name()), nil, 0o600)) // Lost its content.
	require.NoError(t, os.WriteFile(filepath.Join(dir, files[1].Name()), []byte("junk"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(dir, files[2].Name())))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "half.tmp"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), nil, 0o600))

	s = openSpool(t, dir, 1<<20)
	losses := 0
	s.OnLoss(func() { losses++ })
	require.NoError(t, s.Put(batch(2, 1)))
	assert.Equal(t, 4, s.Pending())
	var id collector.BatchID
	b, err := s.Next(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, uint64(4), b.GetSeq(), "damaged and missing files are skipped")
	assert.Equal(t, 2, losses, "whoever keeps tables has to know")
	s.Ack(collector.NewBatchID(1, 4))
	assert.Equal(t, 1, s.Pending())
	b, err = s.Next(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, uint64(2), b.GetBootId())
	s.Ack(collector.NewBatchID(2, 1))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = s.Next(ctx, id)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	damaged, err := filepath.Glob(filepath.Join(dir, "*.damaged"))
	require.NoError(t, err)
	assert.Len(t, damaged, 2)

	require.NoError(t, s.Put(batch(2, 2)))
	waiting, err := filepath.Glob(filepath.Join(dir, "*-*"))
	require.NoError(t, err)
	for _, f := range waiting {
		if !strings.HasSuffix(f, ".damaged") {
			require.NoError(t, os.Remove(f))
		}
	}
	require.NoError(t, s.Put(batch(2, 3)))
	b, err = s.Next(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, uint64(3), b.GetSeq())
	assert.Equal(t, 3, losses, "one that vanished counts as well")
}

func TestSpoolPushesBack(t *testing.T) {
	s := openSpool(t, t.TempDir(), 200)
	require.NoError(t, s.Put(batch(1, 1)))
	done := make(chan error, 2)
	go func() { done <- s.Put(batch(1, 2)) }()
	select {
	case <-done:
		t.Fatal("a full spool must block")
	case <-time.After(50 * time.Millisecond):
	}
	s.Ack(collector.NewBatchID(1, 1))
	require.NoError(t, <-done)
	go func() { done <- s.Put(batch(1, 3)) }()
	time.Sleep(20 * time.Millisecond)
	s.Close()
	require.NoError(t, <-done, "closing frees blocked writers")
	_, err := collector.OpenSpool("/dev/null/x", 1, collector.NewMetrics(prometheus.NewRegistry()))
	assert.Error(t, err)
}

const good = `
id: edge-1
server: {address: "127.0.0.1:1", insecure: true}
spool: {dir: DIR}
bgp:
  asn: 65000
  router_id: 10.0.0.1
  listen: ["127.0.0.1:0"]
  neighbors:
    - {name: a, address: 10.0.0.0/24, addresses: ["2001:db8::9"], asn: 65001, password_file: DIR/pw, families: [vpnv4, l2vpn-evpn]}
    - {name: b, address: "2001:db8::1", asn: 65002}
bmp: {listen: "127.0.0.1:0", routers: [{name: c, address: 10.0.0.9, password_file: DIR/bmp-pw}]}
`

func load(t *testing.T, dir, text string) (*collector.Config, error) {
	t.Helper()
	path := filepath.Join(dir, "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte(strings.ReplaceAll(text, "DIR", dir)), 0o600))
	return collector.LoadConfig(path)
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pw"), []byte("s3cret\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bmp-pw"), []byte("other\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "long"), bytes.Repeat([]byte("x"), 81), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty"), nil, 0o600))
	c, err := load(t, dir, good)
	require.NoError(t, err)
	sc, err := c.Speaker()
	require.NoError(t, err)
	assert.Equal(t, "s3cret", sc.Neighbors[0].Password)
	assert.Len(t, sc.Neighbors[0].Families, 2)
	routers, err := c.BMPRouters()
	require.NoError(t, err)
	assert.Equal(t, "other", routers[0].Password)
	assert.Greater(t, len(sc.Neighbors[1].Families), 6, "all families by default")
	assert.Equal(t, "2001:db8::9", sc.Neighbors[0].Addresses[0].String())
	assert.Equal(t, 128, sc.Neighbors[1].Prefix.Bits())

	for old, change := range map[string][2]string{
		"id must":                   {"id: edge-1", "id: Edge_1"},
		"server.address":            {`address: "127.0.0.1:1", insecure`, `insecure`},
		"server.ca":                 {", insecure: true", ", ca: x"},
		"without cert":              {", insecure: true", ", insecure: true, pass_file: x"},
		"spool.dir":                 {"spool: {dir: DIR}", ""},
		"field asnn":                {"asn: 65000", "asnn: 65000"},
		"router_id":                 {"router_id: 10.0.0.1", ""},
		"bgp.listen":                {`listen: ["127.0.0.1:0"]`, `listen: ["x"]`},
		"parse prefix":              {"10.0.0.0/24", "10.0.0.0/99"},
		"parse address":             {`"2001:db8::1"`, "x"},
		"read password":             {"DIR/pw", "DIR/nope"},
		"is empty":                  {"DIR/pw", "DIR/empty"},
		"addresses":                 {`"2001:db8::9"`, "x"},
		"families":                  {"vpnv4", "ipx"},
		"bmp router":                {"address: 10.0.0.9", "address: x"},
		"bmp router 10.0.0.9: read": {"DIR/bmp-pw", "DIR/nope"},
		"there twice":               {"password_file: DIR/bmp-pw}", "password_file: DIR/bmp-pw}, {name: d, address: 10.0.0.9/32}"},
		"longer than 80":            {"DIR/bmp-pw", "DIR/long"},
		"bgp: ":                     {"  asn: 65000\n", "  asn: 0\n"},
	} {
		require.Contains(t, good, change[0], old)
		_, err := load(t, dir, strings.Replace(good, change[0], change[1], 1))
		require.ErrorContains(t, err, old, old)
	}
	_, err = load(t, dir, "id: a\nserver: {address: x, insecure: true}\nspool: {dir: x}")
	require.ErrorContains(t, err, "bgp.asn")
	_, err = collector.LoadConfig(filepath.Join(dir, "none"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestAssembly(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pw"), []byte("s3cret"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bmp-pw"), []byte("other"), 0o600))
	cfg, err := load(t, dir, good)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	c, err := collector.New(ctx, cfg, quiet)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	require.NoError(t, c.Reload(cfg))
	broken := *cfg
	broken.BMP.Routers = []collector.BMPRouter{{Address: "x"}}
	require.Error(t, c.Reload(&broken))
	broken.BGP.RouterID = "x"
	require.Error(t, c.Reload(&broken))
	time.Sleep(700 * time.Millisecond) // Long enough for the uplink to fail and retry.
	cancel()
	require.NoError(t, <-done)

	broken = *cfg
	broken.Server.Insecure, broken.Server.CA = false, "/none"
	_, err = collector.New(t.Context(), &broken, quiet)
	require.ErrorContains(t, err, "TLS")
	broken = *cfg
	broken.Spool.Dir = "/dev/null/x"
	_, err = collector.New(t.Context(), &broken, quiet)
	require.ErrorContains(t, err, "spool")
	broken = *cfg
	broken.BMP.Listen = "256.0.0.1:1"
	_, err = collector.New(t.Context(), &broken, quiet)
	require.ErrorContains(t, err, "BMP")
}

// Whoever starts the collector again, or removes its folder, must find it at rest.
func TestNothingIsWrittenAfterTheEnd(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pw"), []byte("s3cret"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bmp-pw"), []byte("other"), 0o600))
	cfg, err := load(t, dir, good)
	require.NoError(t, err)
	cfg.Spool.Dir = t.TempDir()
	clock := filepath.Join(cfg.Spool.Dir, "clock")
	require.NoError(t, os.WriteFile(clock, strconv.AppendInt(nil, time.Now().UnixNano(), 10), 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := collector.New(ctx, cfg, quiet)
	require.NoError(t, err)
	// Opening a pipe takes until somebody reads it, like a very slow disk.
	require.NoError(t, syscall.Mkfifo(clock+".tmp", 0o600))
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	testbgp.Eventually(t, "a batch, which moves the clock", func() bool {
		batches, err := filepath.Glob(filepath.Join(cfg.Spool.Dir, "*.batch"))
		return err == nil && len(batches) > 0
	})
	cancel()
	early := false
	select {
	case err = <-done:
		early = true
	case <-time.After(time.Second):
	}
	_, readErr := os.ReadFile(clock + ".tmp")
	require.NoError(t, readErr)
	if !early {
		err = <-done
	}
	require.NoError(t, err)
	assert.False(t, early, "the collector ended while it still wrote its clock")
}

// A restart says nothing about the network, however long the disk takes. If the
// end of a session were recorded, the server would withdraw its whole table.
func TestShutdownIsNotTheEndOfASession(t *testing.T) {
	port := func() int {
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = l.Close() }()
		return l.Addr().(*net.TCPAddr).Port
	}()
	dir := t.TempDir()
	cfg, err := load(t, dir, fmt.Sprintf(`
id: edge-1
server: {address: "127.0.0.1:1", insecure: true}
spool: {dir: DIR/spool}
bgp:
  asn: 65000
  router_id: 10.0.0.1
  listen: ["127.0.0.1:%d"]
  neighbors: [{name: rr1, address: 127.0.0.73, asn: 65000}]
`, port))
	require.NoError(t, err)
	cfg.Settle = 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := collector.New(ctx, cfg, quiet)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	testbgp.Start(t, testbgp.Options{ASN: 65000, CollectorASN: 65000, RouterID: "10.255.0.1", LocalAddress: "127.0.0.73",
		Collector: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, Families: []bgp.Family{bgp.RF_IPv4_UC}})
	testbgp.Eventually(t, "a session", func() bool {
		batches, err := filepath.Glob(filepath.Join(cfg.Spool.Dir, "*.batch"))
		return err == nil && len(batches) > 2 // Its start, the end of its table and the sizes.
	})

	// Opening a pipe takes until somebody reads it, like a very slow disk.
	clock := filepath.Join(cfg.Spool.Dir, "clock.tmp")
	require.NoError(t, syscall.Mkfifo(clock, 0o600))
	cancel()
	time.Sleep(500 * time.Millisecond) // The session ends meanwhile.
	_, err = os.ReadFile(clock)
	require.NoError(t, err)
	require.NoError(t, <-done)

	ups, downs := 0, 0
	s := openSpool(t, cfg.Spool.Dir, 1<<30)
	var last collector.BatchID
	for range s.Pending() {
		b, err := s.Next(t.Context(), last)
		require.NoError(t, err)
		last = collector.NewBatchID(b.GetBootId(), b.GetSeq())
		for _, x := range b.GetControls() {
			if x.GetPeerUp() != nil {
				ups++
			}
			if x.GetPeerDown() != nil {
				downs++
			}
		}
	}
	assert.Equal(t, 1, ups)
	assert.Zero(t, downs)
}

func attrs(n uint64) *pb.Attributes { return &pb.Attributes{Hash: n} }

func TestUnstableRouteIsSummedUp(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	p.SetDamping(5, time.Millisecond)
	pr := peer()
	p.PeerUp(pr)
	require.NoError(t, p.Update(pr, attrs(1), nlri("10.9.0.0/24")))
	for i := range uint64(1000) {
		require.NoError(t, p.Update(pr, attrs(i+1), nlri("10.0.0.0/24")))
	}
	require.NoError(t, p.Update(pr, nil, withdraw("10.9.0.0/24")))
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { p.Run(stop); close(done) }()
	time.Sleep(700 * time.Millisecond)
	close(stop)
	<-done
	rs := s.routes()
	require.Len(t, rs, 9, "the first six states and the last, and both changes of the stable route")
	last := s.batches[len(s.batches)-1]
	assert.Equal(t, uint64(1000), last.GetAttributes()[rs[8].GetAttributes()].GetHash(), "the latest state is never lost")
}

func TestLateEndOfAnOldSession(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	old, now := peer(), peer()
	now.SessionId = 2
	p.PeerUp(old)
	p.PeerUp(now)
	require.NoError(t, p.Update(now, attrs(1), nlri("10.0.0.0/24")))
	require.Error(t, p.Update(old, attrs(2), nlri("10.0.0.0/24")), "the old connection has nothing to say")
	p.EndOfRib(old, "ipv4-unicast")
	p.PeerDown(old, "hold timer expired", speaker.Gone)
	require.NoError(t, p.Update(now, attrs(1), nlri("10.0.0.0/24")))
	p.Flush()
	assert.Len(t, s.routes(), 1, "the new session kept its state")
	for _, b := range s.batches {
		for _, c := range b.GetControls() {
			assert.NotNil(t, c.GetPeerUp(), "nothing else was recorded")
		}
	}
}

func TestSpoolWaitsForABrokenDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s := openSpool(t, dir, 1<<20)
	require.NoError(t, os.RemoveAll(dir))
	done := make(chan error, 1)
	go func() { done <- s.Put(batch(1, 1)) }()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, <-done)
	assert.Equal(t, 1, s.Pending(), "the batch was written once the disk came back")

	require.NoError(t, os.RemoveAll(dir))
	go func() { done <- s.Put(batch(1, 2)) }()
	time.Sleep(50 * time.Millisecond)
	s.Close()
	assert.Error(t, <-done, "shutting down does not wait for it")
}

func TestTextFromRouters(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	for in, want := range map[string]string{
		"M\xfcnchen-1": "M?nchen-1", "pe1\x00\n": "pe1", "\x00": "10.0.0.1", strings.Repeat("ü", 40000): strings.Repeat("ü", 127),
	} {
		pr := &pb.Peer{Id: "p", Router: "10.0.0.1", RouterName: in, SessionId: 1}
		p.PeerUp(pr)
		assert.Equal(t, want, pr.GetRouterName())
		p.PeerDown(pr, in, speaker.Gone)
	}
	for _, b := range s.batches {
		_, err := proto.Marshal(b)
		require.NoError(t, err)
	}
}

func TestBatchesStaySmall(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	pr := peer()
	p.PeerUp(pr)
	many := make([]string, 16000)
	for i := range many {
		many[i] = "65000:12345"
	}
	for i := range uint64(400) {
		require.NoError(t, p.Update(pr, &pb.Attributes{Hash: i, Communities: many}, nlri(strconv.FormatUint(i, 10))))
	}
	p.Flush()
	assert.Len(t, s.routes(), 400)
	for _, b := range s.batches {
		assert.Less(t, proto.Size(b), collector.MaxMessageSize/2)
	}
}

func TestRouterLimit(t *testing.T) {
	p := collector.NewPipeline(&sink{}, 7, 10, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	add := func(table string, from, n int) error {
		var rs []*pb.Route
		for i := range n {
			rs = append(rs, nlri(strconv.Itoa(from+i))...)
		}
		return p.Update(&pb.Peer{Id: table, Router: "r", SessionId: 1}, attrs(1), rs)
	}
	for i := range 6 {
		p.PeerUp(&pb.Peer{Id: strconv.Itoa(i), Router: "r", SessionId: 1})
	}
	for i := range 4 {
		require.NoError(t, add(strconv.Itoa(i), 0, 10))
	}
	require.ErrorIs(t, add("4", 0, 1), speaker.ErrMaxPrefixes)
	p.PeerDown(&pb.Peer{Id: "4", Router: "r", SessionId: 1}, "", speaker.Gone)
	p.PeerDown(&pb.Peer{Id: "0", Router: "r", SessionId: 1}, "", speaker.Gone)
	assert.NoError(t, add("5", 0, 5), "there is room again")
}

// A clock that goes back must not make newer news look older.
func TestClockGoesBack(t *testing.T) {
	dir := t.TempDir()
	const ahead = uint64(4_000_000_000_000_000_000) // In 2096.
	s := openSpool(t, dir, 1<<20)
	assert.Equal(t, uint64(5), s.Start(5))
	b := batch(ahead, 1)
	b.Routes[0].Seq = ahead + 1000
	require.NoError(t, s.Put(b))
	s.Close()
	s = openSpool(t, dir, 1<<20)
	boot := s.Start(5)
	assert.Greater(t, boot, ahead+1000)
	require.NoError(t, s.Put(batch(boot, 1)))
	s.Ack(collector.NewBatchID(ahead, 1))
	assert.Equal(t, 1, s.Pending(), "the new batch comes after the old one")
	s.Ack(collector.NewBatchID(boot, 1))
	s.Close()
	assert.Greater(t, openSpool(t, dir, 1<<20).Start(5), ahead+1000, "also when nothing waits")

	out := &sink{}
	p := collector.NewPipeline(out, boot, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	p.StartAt(boot)
	pr := peer()
	p.PeerUp(pr)
	assert.Greater(t, pr.GetSessionId(), boot)
	require.NoError(t, p.Update(pr, attrs(1), nlri("10.0.0.0/24")))
	p.Flush()
	assert.Greater(t, out.routes()[0].GetSeq(), pr.GetSessionId())
}

func TestSizesOfTablesAreReported(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	pr, empty := peer(), &pb.Peer{Id: "p2", SessionId: 1}
	p.PeerUp(pr)
	p.PeerUp(empty)
	require.NoError(t, p.Update(pr, attrs(1), nlri("10.0.0.0/24")))
	require.NoError(t, p.Update(pr, attrs(2), nlri("10.0.0.0/24")))
	require.NoError(t, p.Update(pr, attrs(1), nlri("10.0.1.0/24")))
	require.NoError(t, p.Update(pr, attrs(1), []*pb.Route{{Family: "vpnv4", Nlri: "10.0.0.0/24"}}))
	require.NoError(t, p.Update(pr, nil, []*pb.Route{{Family: "vpnv4", Nlri: "10.0.0.0/24", Withdrawn: true}}))
	require.NoError(t, p.Update(pr, nil, withdraw("10.0.1.0/24")))
	report := func() map[string]uint64 {
		p.ReportSizes()
		out := map[string]uint64{}
		cs := s.batches[len(s.batches)-1].GetControls()
		for _, x := range cs[len(cs)-1].GetTableSizes().GetSizes() {
			out[x.GetPeerId()+" "+x.GetFamily()] = x.GetRoutes()
		}
		return out
	}
	assert.Equal(t, map[string]uint64{"p1 ": 0, "p1 ipv4-unicast": 1, "p2 ": 0}, report())
	p.PeerDown(pr, "gone", speaker.Gone)
	assert.Equal(t, map[string]uint64{"p2 ": 0}, report())
}

// The server takes a table for complete when its end arrives. Its size must be
// known by then, or people see a complete table without routes.
func TestTheSizeComesBeforeTheEndOfTheTable(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	pr := peer()
	p.PeerUp(pr)
	require.NoError(t, p.Update(pr, attrs(1), nlri("10.0.0.0/24")))
	p.EndOfRib(pr, "ipv4-unicast")
	var size uint64
	for _, b := range s.batches {
		for _, c := range b.GetControls() {
			for _, x := range c.GetTableSizes().GetSizes() {
				size += x.GetRoutes()
			}
			if c.GetEndOfRib() != nil {
				assert.Equal(t, uint64(1), size)
				return
			}
		}
	}
	assert.Fail(t, "the end was not reported")
}

func TestCountsOfTheRouterAreCompared(t *testing.T) {
	s := &sink{}
	p := collector.NewPipeline(s, 7, 0, collector.NewMetrics(prometheus.NewRegistry()), quiet)
	pr := peer()
	pr.Families = []string{"ipv4-unicast", "ipv6-unicast"}
	p.PeerUp(pr)
	require.NoError(t, p.Update(pr, attrs(1), nlri("10.0.0.0/24")))
	report := func() []*pb.RouterCounts {
		p.ReportSizes()
		cs := s.batches[len(s.batches)-1].GetControls()
		return cs[len(cs)-1].GetTableSizes().GetCounts()
	}
	count := func() map[string]string {
		p.Counts(pr, []*pb.RouterCount{{Kind: "table", Value: 9}, {Kind: "table", Family: "ipv4-unicast", Value: 5}, {Kind: "table", Family: "ipv6-unicast"}, {Kind: "rejected", Value: 3}})
		out := map[string]string{}
		got := report()
		require.Len(t, got, 1)
		assert.Equal(t, "p1", got[0].GetPeerId())
		for _, c := range got[0].GetCounts() {
			held := "?"
			if c.Held != nil {
				held = strconv.FormatUint(c.GetHeld(), 10)
			}
			out[c.GetKind()+" "+c.GetFamily()] = strconv.FormatUint(c.GetValue(), 10) + "/" + held
		}
		return out
	}
	assert.Empty(t, report(), "it has not counted yet")
	assert.Equal(t, map[string]string{"table ": "9/?", "table ipv4-unicast": "5/?", "table ipv6-unicast": "0/?", "rejected ": "3/?"}, count(),
		"tables that still arrive are not compared")
	assert.Empty(t, report(), "each count is told once")
	p.EndOfRib(pr, "ipv4-unicast")
	assert.Equal(t, map[string]string{"table ": "9/?", "table ipv4-unicast": "5/1", "table ipv6-unicast": "0/?", "rejected ": "3/?"}, count(),
		"the router may send only some families")
	p.EndOfRib(pr, "ipv6-unicast")
	assert.Equal(t, map[string]string{"table ": "9/1", "table ipv4-unicast": "5/1", "table ipv6-unicast": "0/0", "rejected ": "3/?"}, count())

	old := &pb.Peer{Id: "p1", SessionId: pr.GetSessionId() - 1}
	p.Counts(old, []*pb.RouterCount{{Kind: "table", Value: 9}})
	assert.Empty(t, report(), "of a session that is over")
}
