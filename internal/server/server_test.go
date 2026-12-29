package server_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/server"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfig(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "dsn")
	require.NoError(t, os.WriteFile(secret, []byte("postgres://x\n"), 0o600))
	base := map[string]string{"BGPX_CLICKHOUSE_DSN": "clickhouse://x", "BGPX_POSTGRES_DSN_FILE": secret, "BGPX_ROLES": "api, jobs",
		"BGPX_TRANSIT_FREE_ASNS": "AS174,3356", "BGPX_TRUSTED_PROXIES": "10.0.0.0/8", "BGPX_WEBHOOK_ALLOW": "192.168.0.0/16"}
	c, err := server.LoadConfig(env(base))
	require.NoError(t, err)
	assert.Equal(t, "postgres://x", c.Postgres)
	assert.Equal(t, []string{"api", "jobs"}, c.Roles)
	assert.Equal(t, []uint32{174, 3356}, c.Detect.TransitFree)
	assert.Equal(t, routestore.Retention{Days: 90, DailySnapshots: 7, StatsDays: 730, PublicDays: 90}, c.Retention)

	_, err = server.LoadConfig(env(map[string]string{
		"BGPX_ROLES": "api,ingest,cook", "BGPX_RETENTION_DAYS": "0", "BGPX_TRUSTED_PROXIES": "x", "BGPX_TLS_CERT": "x", "BGPX_ALLOW_PLAIN_HTTP": "maybe",
		"BGPX_TRANSIT_FREE_ASNS": "x", "BGPX_POSTGRES_DSN_FILE": "/nope",
	}))
	for _, want := range []string{"cook", "RETENTION_DAYS", "TRUSTED_PROXIES", "belong together", "true or false", "TRANSIT_FREE", "/nope", "CLICKHOUSE_DSN is required", "POSTGRES_DSN is required", "INGEST_CA"} {
		require.ErrorContains(t, err, want)
	}
	base["BGPX_ROLES"] = ","
	_, err = server.LoadConfig(env(base))
	assert.ErrorContains(t, err, "at least one role")
}

func TestHowLongRoutesAreKept(t *testing.T) {
	base := map[string]string{"BGPX_CLICKHOUSE_DSN": "clickhouse://x", "BGPX_POSTGRES_DSN": "postgres://x", "BGPX_ROLES": "api"}
	for text, want := range map[string]time.Duration{"": 5 * time.Minute, "0": 0, "60": time.Hour} {
		base["BGPX_HOLD_ROUTES_MINUTES"] = text
		c, err := server.LoadConfig(env(base))
		require.NoError(t, err, text)
		assert.Equal(t, want, c.HoldRoutes, text)
	}
	for _, text := range []string{"-1", "61", "soon"} {
		base["BGPX_HOLD_ROUTES_MINUTES"] = text
		_, err := server.LoadConfig(env(base))
		assert.ErrorContains(t, err, "HOLD_ROUTES_MINUTES", text)
	}
}

func TestPasswordSetting(t *testing.T) {
	base := map[string]string{"BGPX_CLICKHOUSE_DSN": "clickhouse://x", "BGPX_POSTGRES_DSN": "postgres://x", "BGPX_ROLES": "api"}
	c, err := server.LoadConfig(env(base))
	require.NoError(t, err)
	assert.Nil(t, c.Passwords, "administrators decide")
	base["BGPX_DISABLE_PASSWORD_LOGIN"] = "false"
	c, err = server.LoadConfig(env(base))
	require.NoError(t, err)
	assert.True(t, *c.Passwords, "the way back in")
	base["BGPX_DISABLE_PASSWORD_LOGIN"] = "true"
	_, err = server.LoadConfig(env(base))
	require.ErrorContains(t, err, "needs another way to sign in")
	base["BGPX_PROXY_AUTH_USER_HEADER"], base["BGPX_PROXY_AUTH_FROM"] = "X-User", "127.0.0.1/32"
	c, err = server.LoadConfig(env(base))
	require.NoError(t, err)
	assert.False(t, *c.Passwords)
}

func free(t *testing.T) string {
	t.Helper()
	lc := net.ListenConfig{}
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := server.Main(t.Context(), args, strings.NewReader(stdin), &out, quiet)
	return out.String(), err
}

func TestCommands(t *testing.T) {
	dir := t.TempDir()
	_, err := run(t, "", "pki", "init", dir)
	require.NoError(t, err)
	_, err = run(t, "", "pki", "issue", dir, "server", "127.0.0.1")
	require.NoError(t, err)
	t.Setenv("BGPX_SECRET_KEY", "")
	pass := filepath.Join(dir, "pass")
	_, err = run(t, "", "collector-pass", "kind-1", pass)
	require.ErrorContains(t, err, "BGPX_SECRET_KEY")
	secret := strings.Repeat("k", 32)
	t.Setenv("BGPX_SECRET_KEY", secret)
	_, err = run(t, "", "collector-pass", "Not A Name", pass)
	require.Error(t, err)
	for range 2 {
		_, err = run(t, "", "collector-pass", "kind-1", pass)
		require.NoError(t, err)
	}
	b, err := os.ReadFile(pass)
	require.NoError(t, err)
	box, err := alert.NewBox(secret)
	require.NoError(t, err)
	assert.Equal(t, box.CollectorPass("kind-1")+"\n", string(b))
	assert.NotEqual(t, box.CollectorPass("kind-1"), box.CollectorPass("kind-2"))
	out, err := run(t, "", "openapi")
	require.NoError(t, err)
	assert.Contains(t, out, "/api/v1/routes/routers")
	out, err = run(t, "", "version")
	require.NoError(t, err)
	assert.NotEmpty(t, out)
	_, err = run(t, "", "help")
	require.NoError(t, err)
	out, err = run(t, "", "user", "create", "x")
	require.Error(t, err)
	assert.Contains(t, out, "Usage")
	_, err = run(t, "", "migrate")
	require.Error(t, err, "no settings")

	t.Setenv("BGPX_CLICKHOUSE_DSN", testdb.RoutesDSN(t))
	t.Setenv("BGPX_POSTGRES_DSN", testdb.MetaDSN(t))
	for k, f := range map[string]string{"CA": "ca.crt", "CERT": "server.crt", "KEY": "server.key"} {
		t.Setenv("BGPX_INGEST_"+k, filepath.Join(dir, f))
	}
	_, err = run(t, "", "migrate")
	require.NoError(t, err)
	_, err = run(t, "long enough secret\n", "user", "create", "root", "admin")
	require.NoError(t, err)
	_, err = run(t, "another long secret", "user", "create", "root", "admin")
	require.NoError(t, err, "running it again resets the password")
	_, err = run(t, "short\n", "user", "create", "bob", "viewer")
	require.Error(t, err)
	_, err = run(t, "long enough secret\n", "user", "create", "bob", "king")
	require.Error(t, err)

	web, metrics := free(t), free(t)
	t.Setenv("BGPX_METRICS_LISTEN", metrics)
	_, err = run(t, "", "health")
	require.Error(t, err, "nothing runs yet")
	t.Setenv("BGPX_HTTP_LISTEN", web)
	t.Setenv("BGPX_METRICS_LISTEN", metrics)
	t.Setenv("BGPX_INGEST_LISTEN", free(t))
	t.Setenv("BGPX_RPKI_SOURCE", filepath.Join(dir, "none.json"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Main(ctx, nil, strings.NewReader(""), io.Discard, quiet) }()
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+metrics+"/readyz", http.NoBody)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 20*time.Second, 50*time.Millisecond)
	_, err = run(t, "", "health")
	require.NoError(t, err)
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, "root", "another long secret")
	assert.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+web+"/api/v1/auth/login", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 5*time.Second, 50*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
}

func TestStartupFailures(t *testing.T) {
	c, err := server.LoadConfig(env(map[string]string{"BGPX_CLICKHOUSE_DSN": "clickhouse://127.0.0.1:1/x", "BGPX_POSTGRES_DSN": "postgres://127.0.0.1:1/x", "BGPX_ROLES": "api", "BGPX_METRICS_LISTEN": "127.0.0.1:0"}))
	require.NoError(t, err)
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	require.ErrorContains(t, server.Run(soon(), c, quiet), "PostgreSQL", "it waits, but not after it was told to stop")
	c.Postgres = "postgres://%zz"
	require.ErrorContains(t, server.Run(t.Context(), c, quiet), "invalid PostgreSQL DSN", "no use in waiting")
	c.Postgres = testdb.MetaDSN(t)
	require.Error(t, server.Run(soon(), c, quiet))
	c.ClickHouse, c.SecretKey = testdb.RoutesDSN(t), "short"
	require.ErrorContains(t, server.Run(t.Context(), c, quiet), "32 characters")
	c.SecretKey, c.Kafka.Brokers, c.Kafka.Username, c.Kafka.Mechanism = "", []string{"x"}, "u", "md5"
	require.ErrorContains(t, server.Run(t.Context(), c, quiet), "mechanism")
	c.Kafka.Brokers, c.Roles, c.IngestCA, c.IngestCert, c.IngestKey = nil, []string{"ingest"}, "/nope", "/nope", "/nope"
	require.ErrorContains(t, server.Run(t.Context(), c, quiet), "/nope")
	c.IngestInsecure, c.IngestListen = true, "256.0.0.1:1"
	require.ErrorContains(t, server.Run(t.Context(), c, quiet), "listen for collectors")
}

func TestSecureCookiesBehindProxy(t *testing.T) {
	for url, plain := range map[string]bool{"": true, "http://lab": true, "https://bgp.example.net": false} {
		env := map[string]string{"BGPX_CLICKHOUSE_DSN": "x", "BGPX_POSTGRES_DSN": "x", "BGPX_ROLES": "api", "BGPX_ALLOW_PLAIN_HTTP": "true", "BGPX_PUBLIC_URL": url}
		c, err := server.LoadConfig(func(k string) string { return env[k] })
		require.NoError(t, err)
		assert.Equal(t, plain, c.PlainHTTP, url)
	}
}

func TestServerAddress(t *testing.T) {
	for _, x := range []struct {
		set, site, listen, want string
		guessed                 bool
	}{
		{"collectors.example.net:8443", "https://bgp.example.net", "", "collectors.example.net:8443", false},
		{"[2001:db8::1]:7443", "", "", "[2001:db8::1]:7443", false},
		{"", "https://bgp.example.net:444/", "", "bgp.example.net:7443", true},
		{"", "https://bgp.example.net", ":9000", "bgp.example.net:9000", true},
		{"", "", "", "", true},
	} {
		c, err := server.LoadConfig(env(map[string]string{"BGPX_SERVER_ADDRESS": x.set, "BGPX_PUBLIC_URL": x.site, "BGPX_INGEST_LISTEN": x.listen,
			"BGPX_CLICKHOUSE_DSN": "clickhouse://x", "BGPX_POSTGRES_DSN": "postgres://x", "BGPX_ROLES": "api"}))
		require.NoError(t, err)
		assert.Equal(t, x.want, c.ServerAddress)
		assert.Equal(t, x.guessed, c.AddressGuessed)
	}
	for _, bad := range []string{"bgp.example.net", "bgp.example.net:0", "x:7443; rm -rf /", "$(id):7443", "a b:1", "bgp.example.net:99999"} {
		_, err := server.LoadConfig(env(map[string]string{"BGPX_SERVER_ADDRESS": bad}))
		assert.ErrorContains(t, err, "BGPX_SERVER_ADDRESS", bad)
	}
}
