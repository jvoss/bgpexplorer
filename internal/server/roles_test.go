package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/server"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

type logged struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logged) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.b.String(), s)
}

// A server that only receives routes may have no way out, and has no use for
// lists from the internet.
func TestOnlyWhoNeedsListsLoadsThem(t *testing.T) {
	t.Setenv("BGPX_CLICKHOUSE_DSN", testdb.RoutesDSN(t))
	t.Setenv("BGPX_POSTGRES_DSN", testdb.MetaDSN(t))
	t.Setenv("BGPX_SECRET_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("BGPX_RPKI_SOURCE", filepath.Join(t.TempDir(), "none.json"))
	t.Setenv("BGPX_UNASSIGNED_SPACE_SOURCES", filepath.Join(t.TempDir(), "none.txt"))
	for role, wanted := range map[string]bool{"api": true, "jobs": true, "ingest": false} {
		t.Run(role, func(t *testing.T) {
			t.Setenv("BGPX_ROLES", role)
			for _, k := range []string{"HTTP", "METRICS", "INGEST"} {
				t.Setenv("BGPX_"+k+"_LISTEN", free(t))
			}
			ctx, cancel := context.WithCancel(t.Context())
			out, done := &logged{}, make(chan error, 1)
			go func() {
				done <- server.Main(ctx, nil, strings.NewReader(""), io.Discard, slog.New(slog.NewTextHandler(out, nil)))
			}()
			lists := func() bool { return out.has("RPKI data") && out.has("unassigned address space") }
			if wanted {
				assert.Eventually(t, lists, 20*time.Second, 20*time.Millisecond)
			} else {
				require.Eventually(t, func() bool { return out.has("accepting collectors") }, 20*time.Second, 20*time.Millisecond)
				assert.Never(t, func() bool { return out.has("RPKI data") || out.has("unassigned address space") }, time.Second, 20*time.Millisecond)
			}
			cancel()
			require.NoError(t, <-done)
		})
	}
}
