package routestore

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
)

// Route is one path for one destination, as one peer announced it.
type Route struct {
	ID        string    `ch:"-" json:"id" doc:"Position in the change log. Opaque and increasing"`
	Time      time.Time `ch:"ts" json:"time" doc:"When this row was recorded"`
	Seq       uint64    `ch:"seq" json:"-"`
	Kind      string    `ch:"kind" json:"kind" enum:"announce,withdraw"`
	Withdrawn uint8     `ch:"withdrawn" json:"-"`
	ChangedAt time.Time `ch:"changed_at" json:"changed_at" doc:"When the route last changed"`
	SessionID uint64    `ch:"session_id" json:"-"`
	// LastKnownSince comes from the sessions, which are not stored here.
	LastKnownSince *time.Time `ch:"-" json:"last_known_since,omitempty" doc:"The session that it came from is down since then. This is the last known route"`

	Collector  string `ch:"collector" json:"collector"`
	Source     string `ch:"source" json:"source" enum:"bgp,bmp"`
	Router     string `ch:"router" json:"router" doc:"Router that told the collector"`
	RouterName string `ch:"router_name" json:"router_name"`
	PeerID     string `ch:"peer_id" json:"peer_id"`
	PeerAddr   string `ch:"peer_addr" json:"peer_address"`
	PeerAS     uint32 `ch:"peer_as" json:"peer_as"`
	PeerRD     string `ch:"peer_rd" json:"peer_rd,omitempty" doc:"VRF of a monitored peer (BMP)"`
	RIB        string `ch:"rib" json:"rib" enum:"adj-in-pre,adj-in-post,loc-rib,adj-out-pre,adj-out-post"`

	Family     string     `ch:"family" json:"family"`
	PrefixAddr netip.Addr `ch:"prefix_addr" json:"-"`
	PrefixLen  uint8      `ch:"prefix_len" json:"-"`
	Prefix     string     `ch:"-" json:"prefix,omitempty" doc:"Destination prefix or host, when the route has one"`
	NLRI       string     `ch:"nlri" json:"nlri" doc:"Route key without the route distinguisher"`
	RD         string     `ch:"rd" json:"rd,omitempty"`
	PathID     uint32     `ch:"path_id" json:"path_id,omitempty"`

	EVPNType    uint8    `ch:"evpn_type" json:"evpn_type,omitempty"`
	ESI         string   `ch:"esi" json:"esi,omitempty"`
	EthernetTag uint32   `ch:"ethernet_tag" json:"ethernet_tag,omitempty"`
	MAC         string   `ch:"mac" json:"mac,omitempty"`
	Gateway     string   `ch:"gateway" json:"gateway,omitempty"`
	Labels      []uint32 `ch:"labels" json:"labels" doc:"MPLS labels, or VNIs when encapsulation is an overlay"`

	Origin           string                     `ch:"origin" json:"origin"`
	ASPath           string                     `ch:"as_path" json:"as_path"`
	ASPathASNs       []uint32                   `ch:"as_path_asns" json:"as_path_asns"`
	ASPathLength     uint16                     `ch:"as_path_length" json:"as_path_length"`
	OriginAS         uint32                     `ch:"origin_as" json:"origin_as,omitempty"`
	NextHop          string                     `ch:"next_hop" json:"next_hop"`
	MED              *uint32                    `ch:"med" json:"med,omitempty"`
	LocalPref        *uint32                    `ch:"local_pref" json:"local_pref,omitempty"`
	AtomicAggregate  uint8                      `ch:"atomic_aggregate" json:"atomic_aggregate,omitempty"`
	Aggregator       string                     `ch:"aggregator" json:"aggregator,omitempty"`
	Communities      []string                   `ch:"communities" json:"communities"`
	LargeCommunities []string                   `ch:"large_communities" json:"large_communities"`
	Meanings         map[string]string          `ch:"-" json:"community_meanings,omitempty" doc:"What its standard and large communities mean, as far as somebody explained them"`
	ExtCommunities   []string                   `ch:"ext_communities" json:"ext_communities"`
	RouteTargets     []string                   `ch:"route_targets" json:"route_targets"`
	OriginatorID     string                     `ch:"originator_id" json:"originator_id,omitempty"`
	ClusterList      []string                   `ch:"cluster_list" json:"cluster_list"`
	AIGP             *uint64                    `ch:"aigp" json:"aigp,omitempty"`
	PMSITunnel       string                     `ch:"pmsi_tunnel" json:"pmsi_tunnel,omitempty"`
	PrefixSID        string                     `ch:"prefix_sid" json:"prefix_sid,omitempty"`
	Encapsulation    string                     `ch:"encapsulation" json:"encapsulation,omitempty"`
	RouterMAC        string                     `ch:"router_mac" json:"router_mac,omitempty"`
	MACMobility      *uint32                    `ch:"mac_mobility" json:"mac_mobility,omitempty"`
	MACSticky        uint8                      `ch:"mac_sticky" json:"mac_sticky,omitempty"`
	RawAttributes    []string                   `ch:"other_attributes" json:"-"`
	OtherAttributes  []bgpdecode.OtherAttribute `ch:"-" json:"other_attributes" doc:"Attributes without a field of their own, explained as far as possible"`
}

const routeColumns = `ts, seq, kind, withdrawn, changed_at, session_id, collector, source, router, router_name,
 peer_id, peer_addr, peer_as, peer_rd, rib, family, prefix_addr, prefix_len, nlri, rd, path_id,
 evpn_type, esi, ethernet_tag, mac, gateway, labels, origin, as_path, as_path_asns, as_path_length, origin_as,
 next_hop, med, local_pref, atomic_aggregate, aggregator, communities, large_communities, ext_communities,
 route_targets, originator_id, cluster_list, aigp, pmsi_tunnel, prefix_sid, encapsulation, router_mac,
 mac_mobility, mac_sticky, other_attributes`

// storedColumns are those a table holds; the others follow from them.
var storedColumns = strings.NewReplacer("ts, seq, kind, withdrawn, changed_at,", "seq, withdrawn,", " as_path,", " as_path_text,").Replace(routeColumns)

// finish fills derived fields after a scan.
func finish(rs []Route) {
	for i := range rs {
		r := &rs[i]
		r.ID = strconv.FormatUint(r.Seq, 10)
		r.Prefix = displayPrefix(r)
		r.Labels = nonNil(r.Labels)
		r.ASPathASNs = nonNil(r.ASPathASNs)
		r.Communities = nonNil(r.Communities)
		r.LargeCommunities = nonNil(r.LargeCommunities)
		r.ExtCommunities = nonNil(r.ExtCommunities)
		r.RouteTargets = nonNil(r.RouteTargets)
		r.ClusterList = nonNil(r.ClusterList)
		r.OtherAttributes = make([]bgpdecode.OtherAttribute, len(r.RawAttributes))
		for j, a := range r.RawAttributes {
			r.OtherAttributes[j] = bgpdecode.Describe(a)
		}
	}
}

// meanings says what communities mean. Routes with the same ones share the
// answer, because hundreds of routers send the same route.
func (s *Store) meanings(ctx context.Context, rs []Route) {
	if s.explain == nil || len(rs) == 0 {
		return
	}
	means := s.explain(ctx)
	known, sets := map[string]string{}, map[string]map[string]string{}
	for i := range rs {
		r := &rs[i]
		if len(r.Communities)+len(r.LargeCommunities) == 0 {
			continue
		}
		all := strings.Join(r.Communities, " ") + " " + strings.Join(r.LargeCommunities, " ")
		set, ok := sets[all]
		if !ok {
			for _, c := range slices.Concat(r.Communities, r.LargeCommunities) {
				text, ok := known[c]
				if !ok {
					text = means(c)
					known[c] = text
				}
				if text == "" {
					continue
				}
				if set == nil {
					set = map[string]string{}
				}
				set[c] = text
			}
			sets[all] = set
		}
		r.Meanings = set
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func displayPrefix(r *Route) string {
	switch {
	case r.Family == "l2vpn-vpls", r.EVPNType == 1, r.EVPNType == 2 && r.PrefixLen == 0:
		return ""
	}
	p := netip.PrefixFrom(r.PrefixAddr.Unmap(), int(r.PrefixLen))
	if !p.IsValid() {
		return ""
	}
	return p.String()
}
