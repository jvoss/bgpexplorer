package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/server"
	"github.com/jvoss/bgpexplorer/internal/testdb"
)

// serve runs a server with the settings of the test until stop is called, and
// says which status a sign-in gets.
func serve(t *testing.T) (login func(name, password string) int, stop func()) {
	t.Helper()
	web := free(t)
	t.Setenv("BGPX_HTTP_LISTEN", web)
	t.Setenv("BGPX_METRICS_LISTEN", free(t))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Main(ctx, nil, strings.NewReader(""), io.Discard, quiet) }()
	login = func(name, password string) (status int) {
		require.Eventually(t, func() bool {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+web+"/api/v1/auth/login", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, name, password)))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			status = resp.StatusCode
			return true
		}, 20*time.Second, 50*time.Millisecond)
		return status
	}
	return login, func() { cancel(); require.NoError(t, <-done) }
}

func TestFirstAdministratorFromSettings(t *testing.T) {
	dsn := testdb.MetaDSN(t)
	t.Setenv("BGPX_CLICKHOUSE_DSN", testdb.RoutesDSN(t))
	t.Setenv("BGPX_POSTGRES_DSN", dsn)
	t.Setenv("BGPX_ROLES", "api")

	t.Setenv("BGPX_ADMIN_PASSWORD", "short")
	_, err := run(t, "")
	require.ErrorIs(t, err, auth.ErrWeakPassword)
	require.ErrorContains(t, err, "BGPX_ADMIN_PASSWORD")

	t.Setenv("BGPX_ADMIN_USER", "Ada")
	t.Setenv("BGPX_ADMIN_PASSWORD", "the very first secret")
	login, stop := serve(t)
	assert.Equal(t, http.StatusOK, login("ada", "the very first secret"))
	stop()

	meta, err := metastore.Open(t.Context(), dsn)
	require.NoError(t, err)
	defer meta.Close()
	u, err := meta.UserByName(t.Context(), "ada")
	require.NoError(t, err)
	assert.Equal(t, "admin", u.Role)

	// It only counts while there is nobody. A forgotten secret must not reset a
	// password, add somebody, or keep the server from starting.
	for _, c := range []struct{ name, password string }{{"ada", "a different secret"}, {"eve", "a different secret"}, {"ada", "short"}} {
		t.Setenv("BGPX_ADMIN_USER", c.name)
		t.Setenv("BGPX_ADMIN_PASSWORD", c.password)
		login, stop = serve(t)
		assert.Equal(t, http.StatusUnauthorized, login(c.name, c.password), c)
		assert.Equal(t, http.StatusOK, login("ada", "the very first secret"), c)
		stop()
	}
}

func TestFirstUserIsMadeOnce(t *testing.T) {
	meta, err := metastore.Open(t.Context(), testdb.MetaDSN(t))
	require.NoError(t, err)
	defer meta.Close()
	require.NoError(t, meta.Migrate(t.Context()))
	made := make([]bool, 8)
	var wg sync.WaitGroup
	for i := range made {
		wg.Go(func() { // Several replicas start at once.
			var err error
			made[i], err = meta.CreateFirstUser(t.Context(), "admin", "hash", "admin")
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	n := 0
	for _, m := range made {
		if m {
			n++
		}
	}
	assert.Equal(t, 1, n)
}
