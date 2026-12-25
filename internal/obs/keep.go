package obs

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// Try runs f and turns a panic into an error, so that a fault in one part
// cannot end the process and everything else it does.
func Try(f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return f()
}

// Keep runs a background loop until the context ends, and starts it again when
// it panics.
func Keep(ctx context.Context, log *slog.Logger, name string, f func(context.Context)) {
	for ctx.Err() == nil {
		if err := Try(func() error { f(ctx); return nil }); err != nil {
			log.Error("background work failed, starting it again", "name", name, "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
