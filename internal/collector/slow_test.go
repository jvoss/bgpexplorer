package collector_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/collector"
)

// deliver changes a route ten times a second, while each batch takes a while to
// store. It returns how many batches were stored, how old the newest stored
// change was in the end, and how many batches waited.
func deliver(t *testing.T, write, away, during time.Duration) (stored int, behind time.Duration, waiting int) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		m := collector.NewMetrics(prometheus.NewRegistry())
		s, err := collector.OpenSpool(t.TempDir(), 1<<30, m)
		require.NoError(t, err)
		p := collector.NewPipeline(s, 7, 0, m, quiet)
		p.SetDamping(-1, time.Second)
		stop, done := make(chan struct{}), make(chan struct{})
		go func() { p.Run(stop); close(done) }()
		pr := peer()
		p.PeerUp(pr)
		start := time.Now()
		var newest atomic.Int64
		newest.Store(start.UnixNano())
		ctx, leave := context.WithCancel(t.Context())
		gone := make(chan struct{})
		go func() { // The server, one batch after the other.
			defer close(gone)
			select {
			case <-ctx.Done():
			case <-time.After(away):
			}
			var last collector.BatchID
			for {
				b, err := s.Next(ctx, last)
				if err != nil {
					return
				}
				time.Sleep(write)
				last = collector.NewBatchID(b.GetBootId(), b.GetSeq())
				s.Ack(last)
				stored++
				if n := len(b.GetRoutes()); n > 0 {
					newest.Store(int64(b.GetRoutes()[n-1].GetSeq()))
				}
			}
		}()
		for i := 0; time.Since(start) < during; i++ {
			require.NoError(t, p.Update(pr, attrs(uint64(1+i%2)), nlri(fmt.Sprintf("10.0.%d.0/24", i/2%200))))
			time.Sleep(100 * time.Millisecond)
		}
		behind, waiting = time.Since(time.Unix(0, newest.Load())), s.Pending()
		close(stop)
		<-done
		leave()
		<-gone
		s.Close()
	})
	return stored, behind, waiting
}

func TestSlowStorageKeepsUp(t *testing.T) {
	_, behind, waiting := deliver(t, 2*time.Second, 0, 5*time.Minute)
	assert.Less(t, behind, 15*time.Second)
	assert.LessOrEqual(t, waiting, 5)
}

func TestFastStorageGetsChangesAtOnce(t *testing.T) {
	stored, behind, _ := deliver(t, 50*time.Millisecond, 0, time.Minute)
	assert.LessOrEqual(t, behind, 700*time.Millisecond)
	assert.Greater(t, stored, 110, "twice a second, as ever")
}

// What waits on disk is still cut into pieces, so that a crash loses little.
func TestAnOutageLeavesFewBatches(t *testing.T) {
	_, _, waiting := deliver(t, 0, time.Hour, 10*time.Minute)
	assert.Greater(t, waiting, 50)
	assert.Less(t, waiting, 100, "a report about sizes every 30 seconds, and changes every 10")
}
