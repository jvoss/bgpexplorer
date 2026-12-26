package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/server"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// proxy stands in front of a database and can freeze it: connections stay
// open and nothing answers, which is worse than a refused connection.
type proxy struct {
	addr, target string
	mu           sync.Mutex
	frozen       bool
	conns        []net.Conn
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &proxy{addr: l.Addr().String(), target: target}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			d := net.Dialer{}
			up, err := d.DialContext(context.Background(), "tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, up)
			p.mu.Unlock()
			go p.pipe(c, up)
			go p.pipe(up, c)
		}
	}()
	return p
}

func (p *proxy) pipe(from, to net.Conn) {
	defer func() { _, _ = from.Close(), to.Close() }()
	buf := make([]byte, 64<<10)
	for {
		n, err := from.Read(buf)
		if err != nil {
			return
		}
		for p.isFrozen() {
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := to.Write(buf[:n]); err != nil {
			return
		}
	}
}

func (p *proxy) isFrozen() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.frozen
}

func (p *proxy) freeze(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = v
	if !v { // What waited is worthless now, as after a restart.
		for _, c := range p.conns {
			_ = c.Close()
		}
		p.conns = nil
	}
}

func through(t *testing.T, dsn string) (string, *proxy) {
	t.Helper()
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	p := newProxy(t, u.Host)
	u.Host = p.addr
	return u.String(), p
}

func TestDatabaseOutages(t *testing.T) {
	routes, ch := through(t, testdb.RoutesDSN(t))
	meta, pg := through(t, testdb.MetaDSN(t))
	web, metrics := free(t), free(t)
	for k, v := range map[string]string{
		"BGPX_CLICKHOUSE_DSN": routes, "BGPX_POSTGRES_DSN": meta, "BGPX_ROLES": "api,ingest,jobs", "BGPX_ALLOW_PLAIN_HTTP": "true",
		"BGPX_HTTP_LISTEN": web, "BGPX_METRICS_LISTEN": metrics, "BGPX_INGEST_LISTEN": free(t), "BGPX_INGEST_ALLOW_INSECURE": "true",
	} {
		t.Setenv(k, v)
	}
	_, err := run(t, "another long secret\n", "user", "create", "root", "admin")
	require.NoError(t, err)

	ch.freeze(true) // The server starts before its database is there.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Main(ctx, nil, strings.NewReader(""), io.Discard, quiet) }()
	time.Sleep(300 * time.Millisecond)
	ch.freeze(false)

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	call := func(method, base, path, body string) (int, string, time.Duration) {
		req, err := http.NewRequestWithContext(ctx, method, "http://"+base+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		began := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return 0, err.Error(), time.Since(began)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), time.Since(began)
	}
	status := func(path string) int { s, _, _ := call("GET", web, "/api/v1"+path, ""); return s }
	reaches := func(what string, want int, path string) {
		t.Helper()
		require.Eventually(t, func() bool { return status(path) == want }, 40*time.Second, 200*time.Millisecond, what)
	}
	require.Eventually(t, func() bool {
		s, _, _ := call("POST", web, "/api/v1/auth/login", `{"username":"root","password":"another long secret"}`)
		return s == 200
	}, 60*time.Second, 200*time.Millisecond, "it starts once the database is there")
	require.Equal(t, 200, status("/routes"))
	page, _, _ := call("GET", web, "/", "") // 404 where the web interface was not built.
	require.Contains(t, []int{200, 404}, page)

	ch.freeze(true)
	reaches("searches are refused", 503, "/routes?q=as1")
	s, body, took := call("GET", web, "/api/v1/routes?q=as2", "")
	assert.Equal(t, 503, s)
	assert.Contains(t, body, "route database")
	assert.Less(t, took, time.Second, "nobody waits for a database that does not answer")
	assert.Equal(t, 200, status("/peers"), "what does not need it still works")
	assert.Equal(t, 200, status("/vrfs"))
	var o struct{ Degraded []string }
	require.Eventually(t, func() bool {
		_, b, _ := call("GET", web, "/api/v1/overview", "")
		return json.Unmarshal([]byte(b), &o) == nil && len(o.Degraded) == 1
	}, 10*time.Second, 200*time.Millisecond)
	assert.Equal(t, []string{"routes"}, o.Degraded)
	s, _, _ = call("GET", metrics, "/readyz", "")
	assert.Equal(t, 200, s, "an orchestrator must not take the whole site away")
	_, body, _ = call("GET", metrics, "/metrics", "")
	assert.Contains(t, body, `bgpx_dependency_up{name="clickhouse"} 0`)
	ch.freeze(false)
	reaches("searches are back", 200, "/routes?q=as3")

	pg.freeze(true)
	reaches("everything is refused", 503, "/vrfs")
	_, _, took = call("GET", web, "/api/v1/vrfs", "")
	assert.Less(t, took, time.Second)
	s, _, _ = call("GET", web, "/", "")
	assert.Equal(t, page, s, "the pages still load, and can say what is wrong")
	pg.freeze(false)
	reaches("everything is back", 200, "/vrfs")

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("did not stop")
	}
}
