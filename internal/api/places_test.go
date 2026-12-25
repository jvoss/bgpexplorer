package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/netbox"
)

// The box of the test server is not reachable, and these tests need one sync
// that nobody asked for by hand.
type clear struct{}

func (clear) OpenText(string, []byte) (string, error) { return "old", nil }

type placesAnswer struct {
	Items    []struct{ Router, Address, Device, Netbox, Given, Location string }
	SyncedAt *time.Time `json:"synced_at"`
	Problem  string
}

func TestNetBoxPlaces(t *testing.T) {
	e := setup(t)
	var empty, broken atomic.Bool
	nb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		answer := `{"results":[]}`
		switch r.URL.Path {
		case "/api/ipam/ip-addresses/":
			if empty.Load() {
				break
			}
			var rows []string
			for _, a := range r.URL.Query()["address"] {
				var n int
				_, _ = fmt.Sscanf(a, "10.0.0.%d", &n)
				switch {
				case n == 2:
					rows = append(rows, `{"address":"10.0.0.2/32","assigned_object":{"name":"eth0","virtual_machine":{"id":2,"name":"vrr1"}}}`)
				case n < 50:
					rows = append(rows, `{"address":"`+a+`/32","vrf":{"name":"LAB"},"assigned_object":{"name":"lo0","device":{"id":99,"name":"other"}}}`,
						fmt.Sprintf(`{"address":"%s/32","assigned_object":{"name":"lo0","device":{"id":9,"name":"dev%d"}}}`, a, n))
				}
			}
			answer = `{"results":[` + strings.Join(rows, ",") + `]}`
		case "/api/dcim/devices/":
			answer = `{"results":[{"id":9,"site":{"id":1,"name":"BER-01"},"location":{"id":4,"name":"Hall 3"},"custom_fields":{"pop":{"id":3,"name":"Berlin PoP"}}}]}`
		case "/api/virtualization/virtual-machines/":
			answer = `{"results":[{"id":2,"site":{"id":2,"name":"PAR-01"}}]}`
		case "/api/dcim/sites/":
			answer = `{"results":[{"id":1,"facility":"IXB","region":{"name":"Germany"},"group":{"name":"Core"},"custom_fields":{"city":"Berlin","code":7}},{"id":2,"region":{"name":"France"}}]}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer nb.Close()

	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, e.meta.CollectorOnline(t.Context(), &metastore.Collector{ID: "col-1", BootID: 1}))
	up := func(name, addr, given string, session int64, addresses ...string) {
		t.Helper()
		require.NoError(t, e.meta.PeerUp(t.Context(), &metastore.Peer{Collector: "col-1", ID: name, Source: "bgp", Router: addr, RouterName: name, Location: given, Families: []string{}, Addresses: addresses, Since: now, SessionID: session}))
	}
	up("rr1", "10.0.0.1", "", 1)
	up("rr2", "10.0.0.2", "", 1)
	up("rr3", "10.0.0.3", "By hand", 1)
	up("rr4", "192.0.2.4", "", 1, "10.0.0.4") // Known by another address.
	up("rr5", "192.0.2.5", "", 1)
	where := func() map[string]string {
		ps, err := e.meta.Peers(t.Context())
		require.NoError(t, err)
		m := map[string]string{}
		for i := range ps {
			m[ps[i].RouterName] = ps[i].Location
		}
		return m
	}

	in := func(places, field string) map[string]any {
		return map[string]any{"enabled": true, "url": nb.URL, "token": "old", "ca": "", "ranges": []string{"10.0.0.0/16"}, "places": places, "places_field": field}
	}
	for _, c := range []struct{ places, field, rr1, rr2 string }{
		{"site", "", "BER-01", "PAR-01"},
		{"location", "", "Hall 3", ""},
		{"site-group", "", "Core", ""},
		{"region", "", "Germany", "France"},
		{"facility", "", "IXB", ""},
		{"site-custom", "city", "Berlin", ""},
		{"site-custom", "code", "7", ""},
		{"device-custom", "pop", "Berlin PoP", ""},
	} {
		w := e.as(auth.Admin, "POST", "/netbox/places/preview", in(c.places, c.field))
		require.Equal(t, 200, w.Code, w.Body.String())
		var got placesAnswer
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.Len(t, got.Items, 5)
		assert.Equal(t, []string{"dev1", c.rr1, c.rr2}, []string{got.Items[0].Device, got.Items[0].Location, got.Items[1].Location}, c.places)
		assert.Equal(t, []string{c.rr1, "By hand"}, []string{got.Items[2].Netbox, got.Items[2].Location}, "what people set comes first")
		assert.Equal(t, c.rr1, got.Items[3].Location, "found by its other address")
		assert.Empty(t, got.Items[4].Device, "outside of the ranges")
	}
	assert.Equal(t, 422, e.as(auth.Admin, "POST", "/netbox/places/preview", map[string]any{"enabled": true, "url": nb.URL, "token": "old", "ca": "", "ranges": []string{"10.0.0.0/16"}}).Code)
	assert.Equal(t, 422, e.as(auth.Admin, "PUT", "/netbox", in("site-custom", " ")).Code)
	assert.Equal(t, 422, e.as(auth.Admin, "PUT", "/netbox", in("planet", "")).Code)
	assert.Equal(t, 403, e.as(auth.Operator, "POST", "/netbox/places/sync", nil).Code)
	assert.Empty(t, where()["rr1"], "a preview changes nothing")

	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/netbox", in("site-custom", "city")).Code)
	require.Equal(t, 204, e.as(auth.Admin, "POST", "/netbox/places/sync", nil).Code)
	assert.Equal(t, map[string]string{"rr1": "Berlin", "rr2": "", "rr3": "By hand", "rr4": "Berlin", "rr5": ""}, where())
	got := get[placesAnswer](e, "/netbox/places")
	assert.NotNil(t, got.SyncedAt)
	assert.Equal(t, "Berlin", got.Items[2].Netbox)

	// A new session and a new description keep it, and so does a location that
	// somebody sets and removes again.
	up("rr1", "10.0.0.1", "", 2)
	assert.Equal(t, "Berlin", where()["rr1"])
	require.NoError(t, e.meta.DescribeRouter(t.Context(), "col-1", "bgp", "10.0.0.1", "Hamburg", nil))
	assert.Equal(t, "Hamburg", where()["rr1"])
	require.NoError(t, e.meta.DescribeRouter(t.Context(), "col-1", "bgp", "10.0.0.1", "", nil))
	assert.Equal(t, "Berlin", where()["rr1"])

	// The job looks up new routers, and the others when it is time again.
	c := netbox.New(e.meta, clear{}, prometheus.NewRegistry())
	for i := 10; i < 20; i++ {
		up(fmt.Sprintf("x%d", i), fmt.Sprintf("10.0.0.%d", i), "", 1)
	}
	require.NoError(t, c.Sync(t.Context(), e.meta, time.Now(), false))
	assert.Equal(t, "Berlin", where()["x10"])
	empty.Store(true)
	require.NoError(t, c.Sync(t.Context(), e.meta, time.Now(), false), "nothing is due")
	later := time.Now().Add(2 * time.Hour)
	require.ErrorIs(t, c.Sync(t.Context(), e.meta, later, false), netbox.ErrShrunk)
	assert.Equal(t, "Berlin", where()["x10"], "an empty NetBox does not take the locations away")
	assert.Contains(t, get[placesAnswer](e, "/netbox/places").Problem, "no longer knows")

	empty.Store(false)
	broken.Store(true)
	w := e.as(auth.Admin, "POST", "/netbox/places/sync", nil)
	assert.Equal(t, 502, w.Code)
	assert.Contains(t, w.Body.String(), "refused the token")
	assert.Equal(t, 422, e.as(auth.Admin, "POST", "/netbox/places/preview", in("region", "")).Code)
	broken.Store(false)
	require.NoError(t, c.Sync(t.Context(), e.meta, later, false))
	assert.Empty(t, get[placesAnswer](e, "/netbox/places").Problem)

	daily := in("region", "")
	daily["places_every"] = 1440
	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/netbox", daily).Code)
	require.NoError(t, c.Sync(t.Context(), e.meta, time.Now(), false), "a new setting makes all of them due")
	assert.Equal(t, "France", where()["rr2"])
	empty.Store(true)
	require.NoError(t, c.Sync(t.Context(), e.meta, later, false), "daily means not after two hours")
	off := in("site", "")
	off["enabled"] = false
	require.Equal(t, 200, e.as(auth.Admin, "PUT", "/netbox", off).Code)
	assert.Equal(t, "By hand", where()["rr3"])
	assert.Empty(t, where()["rr1"], "without NetBox only what people set is left")
}
