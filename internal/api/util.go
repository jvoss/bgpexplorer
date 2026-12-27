package api

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/jvoss/bgpexplorer/internal/webui"
)

func formatID(id int64) string { return strconv.FormatInt(id, 10) }

type concurrency struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *concurrency) enter(key string, limit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n[key] >= limit {
		return false
	}
	c.n[key]++
	return true
}

func (c *concurrency) leave(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n[key]--; c.n[key] <= 0 {
		delete(c.n, key)
	}
}

// cache shares the results of whole-table aggregates between dashboards for a
// few seconds. Keys come from enumerated parameters, so it stays small.
type cache struct {
	group  singleflight.Group
	m      sync.Map
	rounds sync.Map // By key, how often it was forgotten.
}

type cached struct {
	value any
	until time.Time
	round uint64
}

func (c *cache) round(key string) *atomic.Uint64 {
	n, _ := c.rounds.LoadOrStore(key, &atomic.Uint64{})
	return n.(*atomic.Uint64) //nolint:errcheck,forcetypeassert // nothing else is stored
}

// forget drops a result, also one that is being loaded just now: it may have
// read what was there before the change.
func (c *cache) forget(key string) { c.round(key).Add(1) }

var errCacheType = errors.New("cache holds another type")

func remember[T any](ctx context.Context, c *cache, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	round := c.round(key).Load()
	if v, ok := c.m.Load(key); ok {
		if e, ok := v.(cached); ok && e.round == round && time.Now().Before(e.until) {
			if t, ok := e.value.(T); ok {
				return t, nil
			}
		}
	}
	v, err, _ := c.group.Do(key+"\x00"+strconv.FormatUint(round, 10), func() (any, error) {
		// One caller leaving must not fail the others.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		defer cancel()
		v, err := load(lctx)
		if err == nil {
			c.m.Store(key, cached{v, time.Now().Add(ttl), round})
		}
		return v, err
	})
	t, ok := v.(T)
	if err == nil && !ok {
		err = errCacheType
	}
	return t, err
}

// webHandler serves the built interface. Unknown paths get the page itself,
// because the browser does the routing.
func webHandler() http.Handler {
	files := webui.Files()
	server := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if strings.HasPrefix(name, "api/") {
			http.NotFound(w, r)
			return
		}
		if info, err := fs.Stat(files, name); err != nil || info.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, files, "index.html")
			return
		}
		if strings.HasPrefix(name, "assets/") { // Names contain a content hash.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		server.ServeHTTP(w, r)
	})
}
