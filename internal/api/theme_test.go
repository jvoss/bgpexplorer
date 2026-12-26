package api_test

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
)

func TestTheme(t *testing.T) {
	e := setup(t)
	get := func() string { return e.do(&req{method: "GET", path: "/api/v1/theme"}).Body.String() }
	set := func(light, dark map[string]string) int {
		colors := map[string]any{"light": light}
		if dark != nil {
			colors["dark"] = dark
		}
		return e.as(auth.Admin, "PUT", "/theme", map[string]any{"colors": colors}).Code
	}
	light := map[string]string{"primary": "#1b1e22", "accent": "#1D4F91", "background": "#f6f7f7", "surface": "#ffffff", "text": "#1b1e22", "good": "#1a7a3a", "warning": "#8a5600", "critical": "#b82e2b"}
	dark := maps.Clone(light)
	dark["primary"] = "#eceef0"
	with := func(name, value string) map[string]string {
		p := maps.Clone(light)
		if p[name] = value; value == "" {
			delete(p, name)
		}
		return p
	}
	whole := map[string]any{"colors": map[string]any{"light": light, "dark": dark}}

	assert.JSONEq(t, `{}`, get(), "nobody has to sign in, and the default is empty")
	assert.Equal(t, 401, e.do(&req{method: "PUT", path: "/api/v1/theme", body: whole}).Code)
	assert.Equal(t, 403, e.as(auth.Operator, "PUT", "/theme", whole).Code)

	require.Equal(t, 200, set(light, dark))
	want, err := json.Marshal(whole)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), get(), "the colors, and not who chose them")

	for _, bad := range []string{"#12345", "red", "#12345g", "#123456;}", "", "url(x)"} {
		assert.Equal(t, 422, set(with("primary", bad), dark), "%q", bad)
	}
	assert.Equal(t, 422, set(with("link", "#123456"), dark), "a name too many")
	assert.Equal(t, 422, set(light, nil), "only light")
	assert.JSONEq(t, string(want), get(), "a refusal changes nothing")
	assert.Contains(t, e.as(auth.Admin, "GET", "/audit", nil).Body.String(), "theme.change")

	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/theme", map[string]any{}).Code)
	assert.JSONEq(t, `{}`, get(), "back to the default")
	assert.Equal(t, 200, e.as(auth.Admin, "PUT", "/theme", map[string]any{}).Code, "twice is no mistake")
}
