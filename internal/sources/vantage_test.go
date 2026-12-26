package sources_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/sources"
)

// What the internet looks like has to come from every vantage point, not from
// the few paths that are listed.
func TestVantagePointsAreSummedUp(t *testing.T) {
	var peers []string
	for i := range 60 {
		peers = append(peers, fmt.Sprintf(`{"peer_asn":%d,"collector":"amsix","as_path":"%d 3356 13335 13335"}`, 100+i, 100+i))
	}
	peers = append(peers, `{"peer_asn":13335,"collector":"tokyo","as_path":"13335"}`, `{"peer_asn":7,"collector":"tokyo","as_path":"7 174 13335"}`,
		`{"peer_asn":8,"collector":"tokyo","as_path":"8 {1 2}"}`, `{"peer_asn":9,"collector":"tokyo","as_path":""}`)
	s := serve(t, map[string]string{"/guest/prefix/1.1.1.0/24": `[{"prefix":"1.1.1.0/24","origin_asn":13335,"reporting_peers":[` + strings.Join(peers, ",") + `]}]`})
	x, err := (&sources.RouteViews{Client: &sources.Client{HTTP: s.Client()}, Base: s.URL}).LookupPrefix(t.Context(), pfx("1.1.1.0/24"))
	require.NoError(t, err)
	assert.Equal(t, 64, x.Seeing)
	assert.Equal(t, []sources.PublicUpstream{{ASN: 3356, Seeing: 60}, {ASN: 174, Seeing: 1}}, x.Upstreams)
	assert.Equal(t, 1, x.Direct, "the origin itself feeds a collector")
	assert.Equal(t, []sources.PublicLength{{Length: 1, Seeing: 1}, {Length: 3, Seeing: 1}, {Length: 4, Seeing: 60}}, x.Lengths)
	assert.Len(t, x.Paths, 40)
	far := 0
	for _, p := range x.Paths {
		if p.Collector == "tokyo" {
			far++
		}
	}
	assert.Equal(t, 3, far, "every collector has its turn")
}
