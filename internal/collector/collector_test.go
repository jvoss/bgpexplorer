package collector_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type sink struct{ batches []*pb.Batch }

func (s *sink) Put(b *pb.Batch) error { s.batches = append(s.batches, b); return nil }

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
	p.PeerDown(pr, "teardown")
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
	require.NoError(t, s.Put(batch(2, 1)))
	assert.Equal(t, 4, s.Pending())
	var id collector.BatchID
	b, err := s.Next(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, uint64(4), b.GetSeq(), "damaged and missing files are skipped")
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
bmp: {listen: "127.0.0.1:0", routers: [{name: c, address: 10.0.0.9}]}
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
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty"), nil, 0o600))
	c, err := load(t, dir, good)
	require.NoError(t, err)
	sc, err := c.Speaker()
	require.NoError(t, err)
	assert.Equal(t, "s3cret", sc.Neighbors[0].Password)
	assert.Len(t, sc.Neighbors[0].Families, 2)
	assert.Greater(t, len(sc.Neighbors[1].Families), 6, "all families by default")
	assert.Equal(t, "2001:db8::9", sc.Neighbors[0].Addresses[0].String())
	assert.Equal(t, 128, sc.Neighbors[1].Prefix.Bits())

	for old, change := range map[string][2]string{
		"id must":        {"id: edge-1", "id: Edge_1"},
		"server.address": {`address: "127.0.0.1:1", insecure`, `insecure`},
		"server.ca":      {", insecure: true", ""},
		"spool.dir":      {"spool: {dir: DIR}", ""},
		"field asnn":     {"asn: 65000", "asnn: 65000"},
		"router_id":      {"router_id: 10.0.0.1", ""},
		"bgp.listen":     {`listen: ["127.0.0.1:0"]`, `listen: ["x"]`},
		"parse prefix":   {"10.0.0.0/24", "10.0.0.0/99"},
		"parse address":  {`"2001:db8::1"`, "x"},
		"read password":  {"DIR/pw", "DIR/nope"},
		"is empty":       {"DIR/pw", "DIR/empty"},
		"addresses":      {`"2001:db8::9"`, "x"},
		"families":       {"vpnv4", "ipx"},
		"bmp router":     {"address: 10.0.0.9", "address: x"},
		"bgp: ":          {"  asn: 65000\n", "  asn: 0\n"},
	} {
		require.Contains(t, good, change[0], old)
		_, err := load(t, dir, strings.Replace(good, change[0], change[1], 1))
		require.ErrorContains(t, err, old, old)
	}
	_, err = load(t, dir, "id: a\nserver: {address: x, insecure: true}\nspool: {dir: x}")
	require.ErrorContains(t, err, "bgp.neighbors")
	_, err = collector.LoadConfig(filepath.Join(dir, "none"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestAssembly(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pw"), []byte("s3cret"), 0o600))
	cfg, err := load(t, dir, good)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	c, err := collector.New(ctx, cfg, quiet)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	require.NoError(t, c.Reload(ctx, cfg))
	broken := *cfg
	broken.BMP.Routers = []collector.BMPRouter{{Address: "x"}}
	require.Error(t, c.Reload(ctx, &broken))
	broken.BGP.RouterID = "x"
	require.Error(t, c.Reload(ctx, &broken))
	time.Sleep(700 * time.Millisecond) // Long enough for the uplink to fail and retry.
	cancel()
	require.NoError(t, <-done)

	broken = *cfg
	broken.Server.Insecure = false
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
