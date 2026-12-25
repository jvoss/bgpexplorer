package api_test

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

func TestCollectorsJoin(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	type m = map[string]any
	admin := func(want int, method, path string, body any) string {
		t.Helper()
		w := e.as(auth.Admin, method, path, body)
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	type joining struct {
		Enabled     bool                      `json:"enabled"`
		Address     string                    `json:"address"`
		Ranges      []string                  `json:"ranges"`
		Fingerprint string                    `json:"fingerprint"`
		Image       string                    `json:"image"`
		Problem     string                    `json:"problem"`
		Requests    []metastore.CollectorKey  `json:"requests"`
		Codes       []metastore.CollectorCode `json:"codes"`
	}
	state := func() (j joining) {
		t.Helper()
		require.NoError(t, json.Unmarshal([]byte(admin(200, "GET", "/collector-joining", nil)), &j))
		return j
	}
	j := state()
	assert.False(t, j.Enabled, "off until somebody turns it on")
	assert.Contains(t, j.Fingerprint, "SHA256:")
	assert.Empty(t, j.Problem)
	assert.NotEmpty(t, j.Image)
	for _, r := range []auth.Role{auth.Viewer, auth.Operator} {
		assert.Equal(t, 403, e.as(r, "GET", "/collector-joining", nil).Code)
	}

	for _, bad := range []string{"bgp.example.net", "bgp.example.net:0", "x:7443; rm -rf /", "$(id):7443", "a b:1", "bgp.example.net:99999"} {
		admin(422, "PUT", "/collector-joining", m{"enabled": true, "address": bad})
	}
	admin(422, "PUT", "/collector-joining", m{"enabled": true, "ranges": []string{"somewhere"}})
	admin(204, "PUT", "/collector-joining", m{"enabled": true, "address": "[2001:db8::1]:7443", "ranges": []string{"10.1.2.3/8", "192.0.2.1"}})
	j = state()
	assert.True(t, j.Enabled)
	assert.Equal(t, []string{"10.0.0.0/8", "192.0.2.1/32"}, j.Ranges)

	ask := func(key string) {
		t.Helper()
		_, _, err := e.meta.AskToJoin(ctx, &metastore.CollectorKey{Fingerprint: key, Name: "fra-1", RemoteAddr: "192.0.2.1:9"}, nil)
		require.NoError(t, err)
	}
	ask("SHA256:one")
	ask("SHA256:two")
	require.Len(t, state().Requests, 2)
	one, two := "/collector-joining/requests/SHA256:one", "/collector-joining/requests/SHA256:two"
	admin(422, "POST", one+"/accept", m{"id": "Not A Name"})
	assert.Contains(t, admin(422, "POST", one+"/accept", m{"id": "fra-1", "asn": 64500}), "router ID")
	admin(422, "POST", one+"/accept", m{"id": "fra-1", "listen": []string{"eth0"}})
	admin(204, "POST", one+"/accept", m{"id": "fra-1", "location": "Frankfurt", "asn": 64500, "router_id": "192.0.2.10", "bmp_port": 11019})
	assert.Contains(t, admin(409, "POST", two+"/accept", m{"id": "fra-1"}), "replace")
	admin(404, "POST", "/collector-joining/requests/SHA256:none/accept", m{"id": "ams-1"})
	admin(204, "POST", two+"/refuse", nil)
	admin(404, "POST", "/collector-joining/requests/SHA256:none/refuse", nil)
	require.Len(t, state().Requests, 1)

	fra := func() metastore.Collector {
		return get[page[metastore.Collector]](e, "/collectors").Items[0]
	}
	c := fra()
	assert.True(t, c.Joined)
	assert.Equal(t, int64(64500), c.ASN)
	assert.Equal(t, 179, c.BGPPort)
	admin(204, "PUT", "/collectors/fra-1", m{"location": "Munich", "asn": 64501, "router_id": "192.0.2.10"})
	assert.Equal(t, "Munich", fra().Location)
	admin(422, "PUT", "/collectors/fra-1", m{"asn": 64501, "router_id": "x"})
	admin(404, "PUT", "/collectors/none", m{})
	assert.Equal(t, 403, e.as(auth.Operator, "POST", "/collectors/fra-1/revoke", nil).Code)
	admin(204, "POST", "/collectors/fra-1/revoke", nil)
	assert.True(t, fra().Revoked)
	admin(204, "POST", "/collectors/fra-1/restore", nil)
	admin(204, "DELETE", "/collectors/fra-1", nil)

	// One with a certificate would come back by itself.
	require.NoError(t, e.meta.CollectorOnline(ctx, &metastore.Collector{ID: "old-1", Stream: "s"}))
	assert.Contains(t, admin(409, "DELETE", "/collectors/old-1", nil), "Stop this collector")
	admin(404, "PUT", "/collectors/old-1", m{})
	admin(204, "POST", "/collectors/old-1/revoke", nil)
	assert.Contains(t, admin(409, "DELETE", "/collectors/old-1", nil), "certificate")
	admin(204, "POST", "/collectors/old-1/revoke", nil)

	// Nor may its name be forgotten after a key has taken its place.
	ask("SHA256:three")
	admin(204, "POST", "/collector-joining/requests/SHA256:three/accept", m{"id": "old-1", "replace": true})
	assert.Contains(t, admin(409, "DELETE", "/collectors/old-1", nil), "Revoke")
	admin(204, "POST", "/collectors/old-1/revoke", nil)
	assert.Contains(t, admin(409, "DELETE", "/collectors/old-1", nil), "Leave it here")

	before := state().Fingerprint
	assert.Equal(t, 403, e.as(auth.Operator, "POST", "/collector-joining/server-key", nil).Code)
	admin(204, "POST", "/collector-joining/server-key", nil)
	assert.NotEqual(t, before, state().Fingerprint)

	var code struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal([]byte(admin(200, "POST", "/collector-joining/codes", m{"id": "sin-1", "hours": 2})), &code))
	assert.Len(t, code.Code, 26)
	admin(409, "POST", "/collector-joining/codes", m{"id": "old-1"})
	admin(422, "POST", "/collector-joining/codes", m{"id": "sin-2", "hours": 169})
	admin(422, "POST", "/collector-joining/codes", m{"id": "ok", "asn": 1})
	raw := admin(200, "GET", "/collector-joining", nil)
	assert.NotContains(t, raw, code.Code, "shown once")
	admin(204, "DELETE", "/collector-joining/codes/"+strconv.FormatInt(state().Codes[0].ID, 10), nil)
	assert.Empty(t, state().Codes)
	assert.NotContains(t, admin(200, "GET", "/audit?limit=100", nil), code.Code)
}

func TestJoiningWithoutSecretKey(t *testing.T) {
	e := setup(t)
	// As if the key had been sealed with another secret.
	_, err := e.meta.ServerKey(t.Context(), []byte("sealed with something else, long enough to be read"), "SHA256:x")
	require.NoError(t, err)
	w := e.as(auth.Admin, "GET", "/collector-joining", nil)
	require.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "BGPX_SECRET_KEY")
	assert.NotContains(t, w.Body.String(), "sealed with", "the key itself stays inside")
	assert.Contains(t, w.Body.String(), `"unreadable":true`)
	require.Equal(t, 204, e.as(auth.Admin, "POST", "/collector-joining/server-key", nil).Code)
	assert.NotContains(t, e.as(auth.Admin, "GET", "/collector-joining", nil).Body.String(), "problem")
}
