package perspective_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

func TestEgress(t *testing.T) {
	peers := []metastore.Peer{
		{Source: "bgp", RouterName: "pe1", Router: "10.0.0.1", BGPID: "10.255.0.1", Location: "Berlin"},
		{Source: "bmp", RIB: "loc-rib", RouterName: "edge1", Router: "10.0.0.2", BGPID: "10.255.0.2"},
		{Source: "bmp", RIB: "adj-in-pre", RouterName: "edge1", Router: "10.0.0.2", BGPID: "203.0.113.77", Address: "203.0.113.1", ASN: 3356, LocalASN: 64500},
	}
	uses := []routestore.HopUse{
		{Router: "10.0.0.1", RouterName: "pe1", NextHop: "10.255.0.2", Destinations: 90},
		{Router: "10.0.0.1", RouterName: "pe1", NextHop: "10.255.0.1", Destinations: 7},
		{Router: "10.0.0.1", RouterName: "pe1", NextHop: "192.0.2.1", Destinations: 3},
		{Router: "10.0.0.2", RouterName: "edge1", NextHop: "203.0.113.1", Destinations: 95},
		{Router: "10.0.0.2", RouterName: "edge1", NextHop: "0.0.0.0", Destinations: 5},
	}
	rows := perspective.Egress(uses, peers)
	require.Len(t, rows, 2)
	assert.Equal(t, perspective.EgressRow{Router: "edge1", Destinations: 100, Uses: []perspective.EgressUse{{Egress: "edge1", Known: true, Destinations: 100}}}, rows[0])
	assert.Equal(t, perspective.EgressRow{Router: "pe1", Location: "Berlin", Destinations: 100, Uses: []perspective.EgressUse{
		{Egress: "edge1", Known: true, Destinations: 90}, {Egress: "pe1", Known: true, Destinations: 7}, {Egress: "192.0.2.1", Destinations: 3},
	}}, rows[1])

	for i := range 100 {
		uses = append(uses, routestore.HopUse{Router: "10.0.0.1", RouterName: "pe1", NextHop: fmt.Sprintf("198.51.100.%d", i), Destinations: 1})
	}
	rows = perspective.Egress(uses, peers)
	assert.Len(t, rows[1].Uses, 25)
	assert.Equal(t, uint64(200), rows[1].Destinations)
}

// At an exchange, many routers of one network peer with the same address.
func TestSharedNeighbors(t *testing.T) {
	var peers []metastore.Peer
	for _, r := range []string{"fra1", "fra2"} {
		peers = append(peers, metastore.Peer{Source: "bmp", RIB: "adj-in-pre", RouterName: r, Router: "10.0.0." + r[3:], Address: "80.81.192.1", ASN: 6695, LocalASN: 64500})
	}
	rows := perspective.Egress([]routestore.HopUse{
		{Router: "10.0.0.1", RouterName: "fra1", NextHop: "80.81.192.1", Destinations: 5},
		{Router: "10.0.0.2", RouterName: "fra2", NextHop: "80.81.192.1", Destinations: 6},
		{Router: "10.0.0.3", RouterName: "core", NextHop: "80.81.192.1", Destinations: 7},
	}, peers)
	require.Len(t, rows, 3)
	assert.Equal(t, perspective.EgressUse{Egress: "80.81.192.1", Destinations: 7}, rows[0].Uses[0], "either of them")
	assert.Equal(t, perspective.EgressUse{Egress: "fra1", Known: true, Destinations: 5}, rows[1].Uses[0])
	assert.Equal(t, perspective.EgressUse{Egress: "fra2", Known: true, Destinations: 6}, rows[2].Uses[0])
	assert.NotContains(t, perspective.Hops("fra2", peers), "80.81.192.1")
	assert.Contains(t, perspective.Hops("fra1", peers[:1]), "80.81.192.1")
}
