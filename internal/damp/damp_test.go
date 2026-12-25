package damp_test

import (
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/jvoss/bgpexplorer/internal/damp"
)

func TestGate(t *testing.T) {
	now := time.Unix(1e9, 0)
	g := damp.New(func() time.Time { return now })
	a, b := netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")
	var got []time.Duration
	for range 9 {
		now = now.Add(time.Minute)
		got = append(got, g.Ended(a, time.Second, false))
		assert.Zero(t, g.Ended(a, time.Second, false), "its other connections end with it")
	}
	assert.Equal(t, []time.Duration{0, 0, 0, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}, got)
	assert.Equal(t, 5*time.Minute, g.Wait(a))
	assert.Zero(t, g.Wait(b), "one unstable router does not affect another")
	now = now.Add(5 * time.Minute)
	assert.Zero(t, g.Wait(a))
	assert.Zero(t, g.Ended(a, time.Hour, false))
	assert.Zero(t, g.Ended(a, time.Second, false), "a long session clears the record")
	assert.Equal(t, 5*time.Minute, g.Ended(b, time.Hour, true))
	g.Reset()
	assert.Zero(t, g.Wait(b))
	g.Ended(a, time.Second, false)
	now = now.Add(time.Hour)
	g.Ended(b, time.Second, false)
	assert.Zero(t, g.Wait(a))
	assert.NotNil(t, damp.New(nil))
}
