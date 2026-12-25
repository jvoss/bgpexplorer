package auth

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Limiter rate limits by key. Idle keys are forgotten.
type Limiter struct {
	mu    sync.Mutex
	rate  rate.Limit
	burst int
	keys  map[string]*bucket
	swept time.Time
}

type bucket struct {
	l    *rate.Limiter
	used time.Time
}

// NewLimiter allows burst events at once per key, refilled at r.
func NewLimiter(r rate.Limit, burst int) *Limiter {
	return &Limiter{rate: r, burst: burst, keys: map[string]*bucket{}, swept: time.Now()}
}

// Allow takes one token.
func (l *Limiter) Allow(key string) bool { return l.get(key).Allow() }

// Exhausted reports whether the key has no token left, without taking one.
func (l *Limiter) Exhausted(key string) bool { return l.get(key).Tokens() < 1 }

func (l *Limiter) get(key string) *rate.Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.swept) > time.Minute {
		full := time.Duration(float64(l.burst) / float64(l.rate) * float64(time.Second))
		for k, b := range l.keys {
			if now.Sub(b.used) > full { // Refilled, so forgetting changes nothing.
				delete(l.keys, k)
			}
		}
		l.swept = now
	}
	b, ok := l.keys[key]
	if !ok {
		b = &bucket{l: rate.NewLimiter(l.rate, l.burst)}
		l.keys[key] = b
	}
	b.used = now
	return b.l
}
