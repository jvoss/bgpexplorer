package fetch_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/fetch"
)

func TestLoad(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x")
	require.NoError(t, os.WriteFile(file, []byte("hello"), 0o600))
	var got string
	load := func(r io.Reader) error {
		b, err := io.ReadAll(r)
		got = string(b)
		return err
	}
	require.NoError(t, fetch.Load(t.Context(), file, load))
	assert.Equal(t, "hello", got)
	require.ErrorContains(t, fetch.Load(t.Context(), file+"y", load), "open")
	require.ErrorContains(t, fetch.Load(t.Context(), "http://example.net/x", load), "https")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorContains(t, fetch.Load(ctx, "https://127.0.0.1:1/x", load), "download")
}

func TestDownload(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/list" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		_, _ = w.Write([]byte("hello"))
	}))
	defer s.Close()
	before := http.DefaultClient
	http.DefaultClient = s.Client()
	defer func() { http.DefaultClient = before }()
	var got []byte
	load := func(r io.Reader) (err error) { got, err = io.ReadAll(r); return err }
	require.NoError(t, fetch.Load(t.Context(), s.URL+"/list", load))
	assert.Equal(t, "hello", string(got))
	require.ErrorContains(t, fetch.Load(t.Context(), s.URL+"/other", load), "status 418")
	require.ErrorContains(t, fetch.Load(t.Context(), "https://bad host/", load), "request")
}

func TestRepeat(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	n := 0
	fetch.Repeat(ctx, "things", time.Millisecond, slog.New(slog.DiscardHandler), func(context.Context) (int, error) {
		if n++; n == 3 {
			cancel()
		}
		if n == 1 {
			return 0, errors.New("not yet")
		}
		return n, nil
	})
	assert.Equal(t, 3, n)
}
