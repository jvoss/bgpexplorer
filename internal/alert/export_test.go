package alert

import (
	"testing"
	"time"
)

// Away shortens how long rules wait for a router.
func Away(t *testing.T, d time.Duration) {
	was := awayAfter
	awayAfter = d
	t.Cleanup(func() { awayAfter = was })
}
