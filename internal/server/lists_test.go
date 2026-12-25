package server_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/server"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// said collects what the server logs.
type said chan string

func (s said) Enabled(context.Context, slog.Level) bool { return true }
func (s said) WithAttrs([]slog.Attr) slog.Handler       { return s }
func (s said) WithGroup(string) slog.Handler            { return s }
func (s said) Handle(_ context.Context, r slog.Record) error {
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + a.String(); return true })
	select {
	case s <- line:
	default:
	}
	return nil
}

func TestListsAreLoaded(t *testing.T) {
	dir := t.TempDir()
	file := func(name, content string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		return p
	}
	set := map[string]string{
		"BGPX_CLICKHOUSE_DSN": testdb.RoutesDSN(t), "BGPX_POSTGRES_DSN": testdb.MetaDSN(t), "BGPX_ROLES": "jobs", "BGPX_METRICS_LISTEN": free(t),
		"BGPX_AS_NAMES_SOURCE": file("as", "174 COGENT-174, US\n3356 LEVEL3, US\n"), "BGPX_COMMUNITIES_SOURCE": file("communities", "174:21000,North America\n"),
		"BGPX_UNASSIGNED_SPACE_SOURCES": file("v4", "5.45.0.0/16\n") + "," + file("v6", "2001:db8::/32\n"),
		"BGPX_RPKI_SOURCE":              file("roas", `{"roas":[{"asn":1,"prefix":"20.0.0.0/8","maxLength":8}]}`),
	}
	c, err := server.LoadConfig(env(set))
	require.NoError(t, err)
	lines := make(said, 1000)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, c, slog.New(lines)) }()
	missing := map[string]bool{"loaded AS names count=2": true, "loaded communities count=1": true, "loaded unassigned address space count=2": true, "loaded RPKI data count=1": true}
	for limit := time.After(30 * time.Second); len(missing) > 0; {
		select {
		case l := <-lines:
			delete(missing, l)
		case <-limit:
			t.Fatalf("not loaded: %v", missing)
		}
	}
	meta, err := metastore.Open(ctx, c.Postgres)
	require.NoError(t, err)
	es, at, err := meta.PublicCommunities(ctx)
	require.NoError(t, err)
	assert.Len(t, es, 1)
	assert.NotNil(t, at)
	meta.Close()
	cancel()
	require.NoError(t, <-done)

	// What is wrong with a list is said, and stops nothing.
	for k, v := range map[string]string{"AS_NAMES": file("bad1", "<html>"), "COMMUNITIES": file("bad2", "<html>"), "UNASSIGNED_SPACE": filepath.Join(dir, "missing")} {
		key := "BGPX_" + k + "_SOURCE"
		if k == "UNASSIGNED_SPACE" {
			key += "S"
		}
		set[key] = v
	}
	c, err = server.LoadConfig(env(set))
	require.NoError(t, err)
	lines = make(said, 1000)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- server.Run(ctx, c, slog.New(lines)) }()
	for n, limit := 0, time.After(30*time.Second); n < 3; {
		select {
		case l := <-lines:
			if len(l) > 17 && l[:17] == "could not refresh" {
				n++
			}
		case <-limit:
			t.Fatal("no complaint")
		}
	}
	cancel()
	require.NoError(t, <-done)
}
