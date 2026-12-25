// Package fetch reads public data from a file or an HTTPS URL, and keeps it
// fresh.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	maxDownload = 512 << 20
	maxTime     = 5 * time.Minute
)

// Load passes the content of a source to load.
func Load(ctx context.Context, source string, load func(io.Reader) error) error {
	if !strings.Contains(source, "://") {
		f, err := os.Open(source) //nolint:gosec // operator-supplied path
		if err != nil {
			return fmt.Errorf("open: %w", err)
		}
		defer func() { _ = f.Close() }()
		return load(f)
	}
	if !strings.HasPrefix(source, "https://") {
		return errors.New("the source must be a file or an https URL")
	}
	ctx, cancel := context.WithTimeout(ctx, maxTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, http.NoBody)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: status %d", resp.StatusCode)
	}
	return load(io.LimitReader(resp.Body, maxDownload))
}

// Repeat loads now and then periodically, sooner after a failure. What was
// loaded before stays in use when that happens.
func Repeat(ctx context.Context, what string, every time.Duration, log *slog.Logger, load func(context.Context) (count int, err error)) {
	for {
		wait := every
		if n, err := load(ctx); err != nil {
			wait = min(every, time.Minute)
			log.Warn("could not refresh "+what, "error", err)
		} else {
			log.Info("loaded "+what, "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
