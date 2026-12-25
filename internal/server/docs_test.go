package server_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/server"
)

func TestSettingsAreDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/SETTINGS.md")
	require.NoError(t, err)
	// Sign-in settings are read only when their first one is set.
	c, _ := server.LoadConfig(func(k string) string {
		return map[string]string{"BGPX_OIDC_ISSUER": "https://id.example.net", "BGPX_PROXY_AUTH_USER_HEADER": "X-User"}[k]
	})
	require.Greater(t, len(c.Settings), 40)
	for _, s := range c.Settings {
		assert.Contains(t, string(doc), "`"+s.Name+"`", "%s is missing in docs/SETTINGS.md", s.Name)
	}
}
