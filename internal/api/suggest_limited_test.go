package api_test

import (
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// Guests get help while they type, and no name that they may not read.
func TestSuggestionsForGuests(t *testing.T) {
	e := setup(t)
	ctx := t.Context()
	require.NoError(t, e.meta.LoadPublicASNames(ctx, map[uint32]string{13335: "CLOUDFLARENET, US", 64999: "PUBLIC-ACME, US", 65010: "OLD-EXAMPLE, US"}))
	require.NoError(t, e.meta.SaveASRanges(ctx, []metastore.ASRange{
		{First: 64999, Last: 64999, Name: "ACME Bank", Description: "contract 4711"},
		{First: 65000, Last: 65000, Name: "Example Net", Description: "core 4711", Ours: true},
		{First: 65010, Last: 65019, Name: "Example Labs", Ours: true},
	}, false))
	require.NoError(t, e.meta.ImportVRFs(ctx, []metastore.VRF{{Name: "ACME-PROD", Customer: "ACME Bank", Import: []string{"65000:1"}}, {Name: "RED", Customer: "Red customer", Import: []string{"65000:2"}}}))
	require.NoError(t, e.meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	for id, name := range map[string]string{"p5": "INET", "p6": "MGMT"} {
		require.NoError(t, e.meta.PeerUp(ctx, &metastore.Peer{Collector: "col-1", ID: id, Source: "bmp", Router: "10.0.0.1", RouterName: "secret-rr1", Address: "10.0.0.1",
			VRFRD: "0:" + id[1:], VRFName: name, RIB: "loc-rib", Location: "Secret City", Families: []string{}, Since: time.Now(), SessionID: 1}))
	}
	vs, err := e.meta.FindVRFs(ctx, "RED", "", 1)
	require.NoError(t, err)
	require.Len(t, vs, 1)
	ask := func(q string) (int, []api.Suggestion) {
		w := e.do(&req{method: "GET", path: "/api/v1/search/suggestions?q=" + url.QueryEscape(q)})
		var v struct{ Items []api.Suggestion }
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v.Items
	}
	code, _ := ask("cloud")
	assert.Equal(t, 401, code, "without a rule there are no guests")

	require.Equal(t, 200, e.as(auth.Admin, "POST", "/access-rules", map[string]any{"name": "guests", "enabled": true, "guests": true, "groups": []string{}, "role": "limited",
		"global": true, "private": false, "vrfs": []int64{vs[0].ID}, "search": true, "history": false, "ranges": []string{}}).Code)
	require.Equal(t, 204, e.as(auth.Admin, "PUT", "/reported-vrfs", map[string]any{"name": "INET", "guests": true}).Code)
	for q, want := range map[string][]api.Suggestion{
		"cloud":         {{Term: "AS13335", Kind: "as", Name: "CLOUDFLARENET, US", Hint: "AS13335"}},
		"origin:cloud":  {{Term: "origin:13335", Kind: "as", Name: "CLOUDFLARENET, US", Hint: "AS13335"}},
		"as:example":    {{Term: "AS65000", Kind: "as", Name: "Example Net", Hint: "AS65000"}},
		"as:acme":       {{Term: "AS64999", Kind: "as", Name: "PUBLIC-ACME, US", Hint: "AS64999"}},
		"as:bank":       {},
		"as:4711":       {},
		"vrf:":          {{Term: "vrf:INET", Kind: "vrf", Name: "INET"}, {Term: "vrf:RED", Kind: "vrf", Name: "RED"}},
		"vrf:e":         {{Term: "vrf:INET", Kind: "vrf", Name: "INET"}, {Term: "vrf:RED", Kind: "vrf", Name: "RED"}},
		"mgmt":          {},
		"router:s":      {},
		"location:s":    {},
		"secret":        {},
		"table:evpn":    {{Term: "table:evpn", Kind: "table", Name: "evpn", Hint: "IP prefixes, hosts and MAC addresses"}},
		"family:ipv4-u": {{Term: "family:ipv4-unicast", Kind: "family", Name: "ipv4-unicast"}},
	} {
		code, got := ask(q)
		assert.Equal(t, 200, code, q)
		assert.Equal(t, want, got, q)
	}
	_, keys := ask("")
	assert.Greater(t, len(keys), 10)
}
