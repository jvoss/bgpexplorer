package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

// Totals may be some minutes old, and say so. A route that somebody looks up is
// always what the routers say now.
func TestTotalsArePreparedAndRoutesAreLive(t *testing.T) {
	e := setup(t)
	ctx, then := t.Context(), time.Now().Add(-10*time.Minute).Truncate(time.Millisecond).UTC()
	require.NoError(t, e.meta.CollectorOnline(ctx, &metastore.Collector{ID: "col-1", BootID: 1}))
	e.peer("p1", "ber1", "", func(p *metastore.Peer) { p.Router = "10.0.0.1" })
	for name, v := range map[string]any{
		summary.Sizes:   []routestore.FamilyCount{{Family: "ipv4-unicast", Paths: 300_000_000, Destinations: 1_000_000, Peers: 200}},
		summary.Targets: []routestore.TargetUse{{RouteTarget: "1:1", Routes: 5}},
		summary.Distribution(routestore.DistOriginAS, "vpnv4"): []routestore.Bucket{{Key: "13335", Count: 9}, {Key: "15169", Count: 8}},
		summary.Hops("ipv4-unicast"):                           []routestore.HopUse{{Router: "10.0.0.1", RouterName: "old-name", NextHop: "10.9.9.9", Destinations: 4}},
	} {
		require.NoError(t, e.routes.SaveSummaries(ctx, routestore.Summary{Name: name, At: then, Value: v}))
	}
	type counted struct {
		At    time.Time        `json:"counted_at"`
		Items []map[string]any `json:"items"`
	}
	o := get[struct {
		At       time.Time                `json:"counted_at"`
		Families []routestore.FamilyCount `json:"families"`
	}](e, "/overview")
	assert.Equal(t, then, o.At)
	assert.EqualValues(t, 300_000_000, o.Families[0].Paths)
	for path, want := range map[string]map[string]any{
		"/route-targets": {"route_target": "1:1"},
		"/analytics/distribution/origin_as?family=vpnv4&limit=1": {"key": "13335"},
		"/analytics/egress?family=ipv4-unicast":                  {"router": "p1"},
		"/analytics/egress/shares?by=router":                     {"name": "p1"},
	} {
		c := get[counted](e, path)
		assert.Equal(t, then, c.At, path)
		require.Len(t, c.Items, 1, path)
		for k, v := range want {
			assert.Equal(t, v, c.Items[0][k], path)
		}
	}

	find := func() []any {
		return get[map[string][]any](e, "/routes?q=203.0.113.0/24")["items"]
	}
	require.Empty(t, find())
	e.feed.Announce(time.Now(), "ipv4-unicast", "", "203.0.113.0/24")
	require.Len(t, find(), 1)
	e.feed.Withdraw(time.Now(), "ipv4-unicast", "", "203.0.113.0/24")
	require.Empty(t, find())
	assert.Equal(t, http.StatusOK, e.as(auth.Viewer, "GET", "/routes/routers?address=203.0.113.0", nil).Code)
}
