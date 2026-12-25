package obs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/obs"
)

func TestLogger(t *testing.T) {
	t.Setenv("LOG_LEVEL", "debug")
	assert.True(t, obs.Logger().Enabled(t.Context(), slog.LevelDebug))
	t.Setenv("LOG_LEVEL", "nonsense")
	assert.False(t, obs.Logger().Enabled(t.Context(), slog.LevelDebug))
}

func TestServe(t *testing.T) {
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	ready := errors.New("starting")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- obs.Serve(ctx, addr, obs.Registry(), func(context.Context) error { return ready }) }()
	get := func(path string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, http.NoBody)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, ""
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	require.Eventually(t, func() bool { c, _ := get("/healthz"); return c == 200 }, 5*time.Second, 10*time.Millisecond)
	code, body := get("/readyz")
	assert.Equal(t, 503, code)
	assert.NotContains(t, body, "starting")
	ready = nil
	code, _ = get("/readyz")
	assert.Equal(t, 200, code)
	_, body = get("/metrics")
	assert.Contains(t, body, "go_goroutines")
	cancel()
	require.NoError(t, <-done)
	require.Error(t, obs.ServeHTTP(t.Context(), "256.0.0.1:1", http.NotFoundHandler()))
	assert.Error(t, obs.ServeTLS(t.Context(), "127.0.0.1:0", http.NotFoundHandler(), "/nope", "/nope"))
}
