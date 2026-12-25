package obs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/obs"
)

func TestTry(t *testing.T) {
	bad := errors.New("bad")
	require.ErrorIs(t, obs.Try(func() error { return bad }), bad)
	assert.ErrorContains(t, obs.Try(func() error { panic("boom") }), "boom")
}

func TestKeepStartsAgain(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	n := 0
	obs.Keep(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), "x", func(context.Context) {
		if n++; n == 2 {
			cancel()
			return
		}
		panic("boom")
	})
	assert.Equal(t, 2, n)
}
