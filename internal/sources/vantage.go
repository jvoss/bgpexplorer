package sources

import (
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const (
	maxPaths     = 40
	maxUpstreams = 50
	maxHops      = 64 // Longer paths count as this long.
)

// PublicUpstream is a network that passes a prefix on for its origin.
type PublicUpstream struct {
	ASN    uint32 `json:"asn"`
	Seeing int    `json:"seeing" doc:"Vantage points whose path enters the origin through it"`
}

// PublicLength counts the vantage points whose AS path is this long.
type PublicLength struct {
	Length int `json:"length" doc:"AS path length, with prepending"`
	Seeing int `json:"seeing"`
}

// blank has empty lists where a source knows nothing.
func blank(p netip.Prefix) *PublicPrefix {
	return &PublicPrefix{Prefix: p, Origins: []PublicOrigin{}, MoreSpecific: []PublicOrigin{}, Paths: []PublicPath{}, Facts: []PublicFact{}, Upstreams: []PublicUpstream{}, Lengths: []PublicLength{}}
}

// vantage sums up what all vantage points see. Only some of their paths are
// kept, taken from the collectors in turn, so that no place hides the others.
type vantage struct {
	seeing, direct int
	upstreams      map[uint32]int
	lengths        map[int]int
	origins        map[uint32]bool
	had            map[string]bool
	order          []string
	paths          map[string][]PublicPath // By collector.
}

func newVantage() *vantage {
	return &vantage{upstreams: map[uint32]int{}, lengths: map[int]int{}, origins: map[uint32]bool{}, had: map[string]bool{}, paths: map[string][]PublicPath{}}
}

func (v *vantage) add(x PublicPath) {
	v.seeing++
	if x.ASPath == "" {
		return
	}
	if v.paths[x.Collector] == nil {
		v.order = append(v.order, x.Collector)
		v.paths[x.Collector] = []PublicPath{}
	}
	if !v.had[x.ASPath] && len(v.paths[x.Collector]) < maxPaths {
		v.had[x.ASPath] = true
		v.paths[x.Collector] = append(v.paths[x.Collector], x)
	}
	var path []uint32
	for _, f := range strings.Fields(x.ASPath) {
		n, err := strconv.ParseUint(f, 10, 32)
		if err != nil {
			return // A set does not say who passed it to whom.
		}
		path = append(path, uint32(n))
	}
	if len(path) == 0 {
		return
	}
	v.lengths[min(len(path), maxHops)]++
	origin := path[len(path)-1]
	v.origins[origin] = true
	for len(path) > 0 && path[len(path)-1] == origin {
		path = path[:len(path)-1]
	}
	if len(path) == 0 {
		v.direct++
		return
	}
	v.upstreams[path[len(path)-1]]++
}

func (v *vantage) into(out *PublicPrefix) {
	out.Seeing, out.Direct = v.seeing, v.direct
	for n, c := range v.upstreams {
		out.Upstreams = append(out.Upstreams, PublicUpstream{n, c})
	}
	slices.SortFunc(out.Upstreams, func(a, b PublicUpstream) int { return cmp.Or(b.Seeing-a.Seeing, cmp.Compare(a.ASN, b.ASN)) })
	out.Upstreams = out.Upstreams[:min(len(out.Upstreams), maxUpstreams)]
	for _, l := range slices.Sorted(maps.Keys(v.lengths)) {
		out.Lengths = append(out.Lengths, PublicLength{l, v.lengths[l]})
	}
	for i := 0; i < maxPaths && len(out.Paths) < maxPaths; i++ {
		for _, c := range v.order {
			if i < len(v.paths[c]) && len(out.Paths) < maxPaths {
				out.Paths = append(out.Paths, v.paths[c][i])
			}
		}
	}
}
