package api_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
)

func TestTurningPasswordsOff(t *testing.T) {
	e := setup(t)
	_, token, err := auth.New(e.meta).LoginSSO(t.Context(), "idp\n1", "ada", "admin", []string{"net-admins"})
	require.NoError(t, err)
	sso := map[string]string{"Cookie": "__Host-bgpx_session=" + token}
	local := map[string]string{"Cookie": e.login("admin", password)}
	key := map[string]string{"Authorization": "Bearer " + e.keys[auth.Viewer]}
	ask := func(h map[string]string, method, path string, body any) (int, string) {
		w := e.do(&req{method: method, path: "/api/v1" + path, header: h, body: body})
		return w.Code, w.Body.String()
	}
	set := func(h map[string]string, on bool) int {
		code, _ := ask(h, "PUT", "/sign-in", map[string]any{"passwords": on})
		return code
	}
	login := func() int {
		code, _ := ask(nil, "POST", "/auth/login", map[string]string{"username": "admin", "password": password})
		return code
	}
	options := func() string { _, b := ask(nil, "GET", "/auth/options", nil); return b }

	code, body := ask(sso, "GET", "/sign-in", nil)
	require.Equal(t, 200, code)
	assert.JSONEq(t, `{"passwords":true,"fixed":false,"available":true}`, body)
	assert.Equal(t, 403, set(key, false))
	assert.Equal(t, 409, set(local, false), "who has only a password would lock themselves out")
	assert.Contains(t, options(), `"password":true`)

	require.Equal(t, 200, set(sso, false))
	assert.Contains(t, options(), `"password":false`)
	assert.Equal(t, 403, login())
	code, _ = ask(local, "GET", "/auth/me", nil)
	assert.Equal(t, 401, code, "sessions of local accounts end")
	for who, h := range map[string]map[string]string{"single sign-on": sso, "a key": key} {
		code, _ = ask(h, "GET", "/auth/me", nil)
		assert.Equal(t, 200, code, who)
	}
	_, body = ask(sso, "GET", "/sign-in", nil)
	assert.Contains(t, body, `"updated_by":"ada"`)
	_, body = ask(sso, "GET", "/audit", nil)
	assert.Contains(t, body, "sign-in.change")

	assert.Equal(t, 200, set(sso, true))
	assert.Equal(t, 200, login())

	require.Equal(t, 200, set(sso, false))
	yes, no := true, false
	e.serve(func(c *api.Config) { c.Passwords = &yes })
	assert.Equal(t, 200, login(), "the setting of the server is the way back")
	assert.Equal(t, 409, set(sso, false), "and then nobody changes it here")
	require.NoError(t, e.meta.SetSignIn(t.Context(), true, "ada"))
	e.serve(func(c *api.Config) { c.Passwords = &no })
	assert.Equal(t, 403, login())
	assert.Equal(t, 409, set(sso, true))

	require.NoError(t, e.meta.SetSignIn(t.Context(), false, "ada"))
	e.serve(func(c *api.Config) { c.Proxy = nil })
	assert.Equal(t, 200, login(), "without another way in, passwords work")
	assert.Equal(t, 409, set(sso, false))
}
