package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/netbox"
)

func TestNetBox(t *testing.T) {
	e := setup(t)
	var asked, down atomic.Int64
	var last atomic.Value
	nb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		last.Store(r.URL.Path + "?" + r.URL.RawQuery)
		if a := r.Header.Get("Authorization"); a != "Token old" && a != "Bearer nbt_k.new" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if down.Load() > 0 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		answer := `{}`
		switch r.URL.Path {
		case "/api/status/":
			answer = `{"netbox-version":"4.6.1"}`
		case "/api/ipam/ip-addresses/":
			answer = `{"results":[
				{"id":7,"address":"10.0.0.1/31","dns_name":"pe1.example.net","description":"Core","status":{"value":"active","label":"Active"},"role":null,"tenant":{"id":1,"name":"Backbone"},"vrf":null,
				 "assigned_object_type":"dcim.interface","assigned_object":{"id":3,"name":"et-0/0/0","device":{"id":9,"name":"ber-pe1"}}},
				{"id":8,"address":"10.0.0.2/32","dns_name":"","description":"","status":null,"assigned_object":{"id":4,"name":"eth0","virtual_machine":{"id":2,"name":"rr1"}}},
				{"id":9,"address":"10.9.9.9/32"}]}`
		case "/api/dcim/devices/":
			answer = `{"results":[{"id":9,"site":{"id":1,"name":"Berlin"}}]}`
		case "/api/ipam/prefixes/":
			answer = `{"results":[{"id":1,"prefix":"10.0.0.0/8","status":{"label":"Container"},"site":{"name":"Everywhere"}},
				{"id":2,"prefix":"10.0.0.0/24","description":"Loopbacks","role":{"name":"Infra"},"scope":{"name":"Berlin"},"vlan":{"display":"core (10)"},"vrf":{"name":"MGMT"}}]}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer nb.Close()

	in := func(change map[string]any) map[string]any {
		v := map[string]any{"enabled": true, "url": nb.URL + "/", "token": "old", "ca": "", "ranges": []string{"10.0.0.0/16"}}
		for k, x := range change {
			if v[k] = x; x == nil {
				delete(v, k)
			}
		}
		return v
	}
	assert.Equal(t, 409, e.as(auth.Viewer, "GET", "/netbox/addresses?address=10.0.0.1", nil).Code, "it starts off")
	for name, bad := range map[string]map[string]any{"url": {"url": "netbox"}, "user in url": {"url": "https://a:b@x"}, "no range": {"ranges": []string{}}, "no token": {"token": nil}, "ca": {"ca": "x"}, "mapped": {"ranges": []string{"::ffff:10.0.0.0/112"}}} {
		assert.Equal(t, 422, e.as(auth.Admin, "PUT", "/netbox", in(bad)).Code, name)
	}
	assert.Equal(t, 403, e.as(auth.Operator, "PUT", "/netbox", in(nil)).Code)
	w := e.as(auth.Admin, "POST", "/netbox/test", in(map[string]any{"token": "wrong"}))
	assert.Equal(t, 422, w.Code)
	assert.Contains(t, w.Body.String(), "refused the token")
	assert.JSONEq(t, `{"version":"4.6.1"}`, e.as(auth.Admin, "POST", "/netbox/test", in(nil)).Body.String())

	w = e.as(auth.Admin, "PUT", "/netbox", in(nil))
	require.Equal(t, 200, w.Code, w.Body.String())
	shown := e.as(auth.Viewer, "GET", "/netbox", nil).Body.String()
	assert.Contains(t, shown, `"has_token":true`)
	assert.NotContains(t, shown, "old", "the token never leaves")

	asked.Store(0)
	as := get[page[netbox.NetBoxAddress]](e, "/netbox/addresses?address=10.0.0.1&address=10.0.0.2&address=10.0.0.3&address=192.0.2.1&address=x").Items
	require.Len(t, as, 2, "what was not asked for is dropped")
	assert.Equal(t, "ber-pe1", as[0].Device)
	assert.Equal(t, "et-0/0/0", as[0].Interface)
	assert.Equal(t, "Berlin", as[0].Site)
	assert.Equal(t, nb.URL+"/ipam/ip-addresses/7/", as[0].URL)
	assert.Equal(t, "rr1", as[1].Device)
	assert.EqualValues(t, 2, asked.Load())
	get[page[netbox.NetBoxAddress]](e, "/netbox/addresses?address=10.0.0.3&address=10.0.0.1")
	assert.EqualValues(t, 2, asked.Load(), "answers are remembered, also empty ones")
	assert.Empty(t, get[page[netbox.NetBoxAddress]](e, "/netbox/addresses?address=8.8.8.8").Items)
	assert.Empty(t, get[page[netbox.NetBoxPrefix]](e, "/netbox/prefixes?resource=10.1.0.0/16").Items)
	assert.EqualValues(t, 2, asked.Load(), "nothing outside of the ranges is asked about")

	ps := get[page[netbox.NetBoxPrefix]](e, "/netbox/prefixes?resource=10.0.0.1").Items
	assert.Equal(t, "/api/ipam/prefixes/?contains=10.0.0.1%2F32&limit=200", last.Load())
	require.Len(t, ps, 2)
	assert.Equal(t, "Loopbacks", ps[0].Description, "the most specific comes first")
	assert.Equal(t, []string{"Berlin", "core (10)", "MGMT", "Infra"}, []string{ps[0].Site, ps[0].VLAN, ps[0].VRF, ps[0].Role})
	assert.Equal(t, "Everywhere", ps[1].Site)
	assert.Equal(t, 422, e.as(auth.Viewer, "GET", "/netbox/prefixes?resource=x", nil).Code)

	// The token goes to a new address only when somebody enters it again.
	assert.Equal(t, 422, e.as(auth.Admin, "PUT", "/netbox", in(map[string]any{"token": nil, "url": "http://elsewhere.example"})).Code)
	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/netbox", in(map[string]any{"token": "nbt_k.new"})).Code)
	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/netbox", in(map[string]any{"token": nil})).Code, "the saved token stays")
	down.Store(1)
	w = e.as(auth.Viewer, "GET", "/netbox/addresses?address=10.0.0.9", nil)
	assert.Equal(t, 502, w.Code)
	var problem struct{ Detail string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &problem))
	assert.NotContains(t, problem.Detail, nb.URL)
	n := asked.Load()
	assert.Equal(t, 502, e.as(auth.Viewer, "GET", "/netbox/addresses?address=10.0.0.9", nil).Code)
	assert.Equal(t, n, asked.Load(), "an outage is remembered for a while")
}
