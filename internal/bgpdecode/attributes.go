package bgpdecode

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/cespare/xxhash/v2"
	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"google.golang.org/protobuf/proto"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

const (
	encapVXLAN    = "vxlan"
	encapNVGRE    = "nvgre"
	encapGENEVE   = "geneve"
	encapVXLANGPE = "vxlan-gre"
)

var wellKnownCommunities = map[uint32]string{
	0xFFFF0000: "graceful-shutdown",
	0xFFFF0001: "accept-own",
	0xFFFF0006: "llgr-stale",
	0xFFFF0007: "no-llgr",
	0xFFFF029A: "blackhole",
	0xFFFFFF01: "no-export",
	0xFFFFFF02: "no-advertise",
	0xFFFFFF03: "no-export-subconfed",
	0xFFFFFF04: "no-peer",
}

// FormatCommunity renders a standard community, using RFC names where defined.
func FormatCommunity(c uint32) string {
	if name, ok := wellKnownCommunities[c]; ok {
		return name
	}
	return strconv.FormatUint(uint64(c>>16), 10) + ":" + strconv.FormatUint(uint64(c&0xffff), 10)
}

// decodeAttributes flattens path attributes. MP_REACH and MP_UNREACH are
// handled by the caller, apart from the next hop, which it supplies.
func decodeAttributes(attrs []bgp.PathAttributeInterface, nextHop string) *pb.Attributes {
	out := &pb.Attributes{NextHop: nextHop}
	var path []bgp.AsPathParamInterface
	var as4 []*bgp.As4PathParam

	for _, a := range attrs {
		switch v := a.(type) {
		case *bgp.PathAttributeOrigin:
			out.Origin = originName(v.Value)
		case *bgp.PathAttributeAsPath:
			path = v.Value
		case *bgp.PathAttributeAs4Path:
			as4 = v.Value
		case *bgp.PathAttributeNextHop:
			if out.NextHop == "" {
				out.NextHop = v.Value.String()
			}
		case *bgp.PathAttributeMultiExitDisc:
			out.Med = proto.Uint32(v.Value)
		case *bgp.PathAttributeLocalPref:
			out.LocalPref = proto.Uint32(v.Value)
		case *bgp.PathAttributeAtomicAggregate:
			out.AtomicAggregate = true
		case *bgp.PathAttributeAggregator:
			// AS_TRANS here means the real ASN is in AS4_AGGREGATOR.
			if out.Aggregator == "" {
				out.Aggregator = fmt.Sprintf("%d %s", v.Value.AS, v.Value.Address)
			}
		case *bgp.PathAttributeAs4Aggregator:
			out.Aggregator = fmt.Sprintf("%d %s", v.Value.AS, v.Value.Address)
		case *bgp.PathAttributeCommunities:
			for _, c := range v.Value {
				out.Communities = append(out.Communities, FormatCommunity(c))
			}
		case *bgp.PathAttributeLargeCommunities:
			for _, c := range v.Values {
				out.LargeCommunities = append(out.LargeCommunities, c.String())
			}
		case *bgp.PathAttributeExtendedCommunities:
			for _, c := range v.Value {
				addExtended(out, c)
			}
		case *bgp.PathAttributeOriginatorId:
			out.OriginatorId = v.Value.String()
		case *bgp.PathAttributeClusterList:
			for _, c := range v.Value {
				out.ClusterList = append(out.ClusterList, c.String())
			}
		case *bgp.PathAttributeAigp:
			for _, t := range v.Values {
				if m, ok := t.(*bgp.AigpTLVIgpMetric); ok {
					out.Aigp = proto.Uint64(m.Metric)
				}
			}
		case *bgp.PathAttributePmsiTunnel:
			out.PmsiTunnel = v.TunnelType.String()
			if v.TunnelID != nil {
				out.PmsiTunnel += " " + v.TunnelID.String()
			}
		case *bgp.PathAttributePrefixSID:
			out.PrefixSid = marshalOther(v)
		case *bgp.PathAttributeMpReachNLRI, *bgp.PathAttributeMpUnreachNLRI:
		default:
			out.Other = append(out.Other, formatOther(a))
		}
	}

	setASPath(out, mergeAS4Path(path, as4))
	sort.Strings(out.GetOther())
	out.Hash = hashAttributes(out)
	return out
}

func originName(v uint8) string {
	switch v {
	case bgp.BGP_ORIGIN_ATTR_TYPE_IGP:
		return "igp"
	case bgp.BGP_ORIGIN_ATTR_TYPE_EGP:
		return "egp"
	default:
		return "incomplete"
	}
}

func marshalOther(a bgp.PathAttributeInterface) string {
	b, err := json.Marshal(a)
	if err != nil {
		return a.String()
	}
	return string(b)
}

func formatOther(a bgp.PathAttributeInterface) string {
	if u, ok := a.(*bgp.PathAttributeUnknown); ok {
		return fmt.Sprintf("type %d: 0x%s", uint8(u.GetType()), hex.EncodeToString(u.Value))
	}
	return fmt.Sprintf("type %d: %s", uint8(a.GetType()), marshalOther(a))
}

// asSegment is one AS_PATH segment, independent of its wire encoding.
type asSegment struct {
	typ  uint8
	asns []uint32
}

func (s asSegment) length() int {
	switch s.typ {
	case bgp.BGP_ASPATH_ATTR_TYPE_SEQ:
		return len(s.asns)
	case bgp.BGP_ASPATH_ATTR_TYPE_SET:
		return 1
	default:
		return 0
	}
}

// mergeAS4Path rebuilds the true path on sessions without four-octet ASN
// support, following RFC 6793 section 4.2.3: keep the leading part of AS_PATH
// that AS4_PATH does not cover, then append AS4_PATH.
func mergeAS4Path(path []bgp.AsPathParamInterface, as4 []*bgp.As4PathParam) []asSegment {
	segs := make([]asSegment, 0, len(path))
	total := 0
	for _, p := range path {
		s := asSegment{typ: p.GetType(), asns: p.GetAS()}
		total += s.length()
		segs = append(segs, s)
	}
	if len(as4) == 0 {
		return segs
	}
	tail := make([]asSegment, 0, len(as4))
	tailLen := 0
	for _, p := range as4 {
		s := asSegment{typ: p.Type, asns: p.AS}
		tailLen += s.length()
		tail = append(tail, s)
	}
	if tailLen > total {
		return segs // RFC 6793: ignore an AS4_PATH longer than AS_PATH.
	}
	keep := total - tailLen
	merged := make([]asSegment, 0, len(segs)+len(tail))
	for _, s := range segs {
		if keep <= 0 {
			break
		}
		if s.typ == bgp.BGP_ASPATH_ATTR_TYPE_SEQ && len(s.asns) > keep {
			s.asns = s.asns[:keep]
		}
		keep -= s.length()
		merged = append(merged, s)
	}
	return append(merged, tail...)
}

func setASPath(out *pb.Attributes, segs []asSegment) {
	parts := make([]string, 0, len(segs))
	length := 0
	for _, s := range segs {
		out.AsPathAsns = append(out.AsPathAsns, s.asns...)
		length += s.length()
		strs := make([]string, len(s.asns))
		for i, as := range s.asns {
			strs[i] = strconv.FormatUint(uint64(as), 10)
		}
		switch s.typ {
		case bgp.BGP_ASPATH_ATTR_TYPE_SET:
			parts = append(parts, "{"+strings.Join(strs, ",")+"}")
		case bgp.BGP_ASPATH_ATTR_TYPE_CONFED_SEQ:
			parts = append(parts, "("+strings.Join(strs, " ")+")")
		case bgp.BGP_ASPATH_ATTR_TYPE_CONFED_SET:
			parts = append(parts, "["+strings.Join(strs, ",")+"]")
		default:
			parts = append(parts, strings.Join(strs, " "))
		}
	}
	out.AsPath = strings.Join(parts, " ")
	out.AsPathLength = uint32(length)
	if n := len(segs); n > 0 && segs[n-1].typ == bgp.BGP_ASPATH_ATTR_TYPE_SEQ && len(segs[n-1].asns) > 0 {
		last := segs[n-1].asns
		out.OriginAs = last[len(last)-1]
	}
}

// addExtended records an extended community in the generic list and, where the
// meaning is known, in a dedicated field.
func addExtended(out *pb.Attributes, c bgp.ExtendedCommunityInterface) {
	_, sub := c.GetTypes()
	text := c.String()
	switch v := c.(type) {
	case *bgp.TwoOctetAsSpecificExtended:
		text = FormatASPair(uint32(v.AS), v.LocalAdmin, false)
		text = admin(out, sub, v.IsTransitive, text)
	case *bgp.FourOctetAsSpecificExtended:
		text = FormatASPair(v.AS, uint32(v.LocalAdmin), true)
		text = admin(out, sub, v.IsTransitive, text)
	case *bgp.IPv4AddressSpecificExtended:
		text = admin(out, sub, v.IsTransitive, text)
	case *bgp.EncapExtended:
		out.Encapsulation = v.TunnelType.String()
		text = "encap:" + out.GetEncapsulation()
	case *bgp.RouterMacExtended:
		out.RouterMac = v.Mac.String()
		text = "router-mac:" + out.GetRouterMac()
	case *bgp.MacMobilityExtended:
		out.MacMobility = proto.Uint32(v.Sequence)
		out.MacSticky = v.IsSticky
		text = fmt.Sprintf("mac-mobility:%d", v.Sequence)
		if v.IsSticky {
			text += ":sticky"
		}
	case *bgp.ColorExtended:
		text = fmt.Sprintf("color:%d", v.Color)
	case *bgp.ESILabelExtended:
		mode := "all-active"
		if v.IsSingleActive {
			mode = "single-active"
		}
		text = fmt.Sprintf("esi-label:%d:%s", v.Label, mode)
	case *bgp.ESImportRouteTarget:
		text = "es-import:" + v.ESImport.String()
	case *bgp.UnknownExtended:
		text = fmt.Sprintf("unknown:0x%02x%s", uint8(v.Type), hex.EncodeToString(v.Value))
	}
	out.ExtCommunities = append(out.ExtCommunities, text)
}

// admin labels AS- and address-specific communities by subtype and collects
// route targets.
func admin(out *pb.Attributes, sub bgp.ExtendedCommunityAttrSubType, transitive bool, value string) string {
	switch {
	case sub == bgp.EC_SUBTYPE_ROUTE_TARGET && transitive:
		out.RouteTargets = append(out.RouteTargets, value)
		return "rt:" + value
	case sub == bgp.EC_SUBTYPE_ROUTE_ORIGIN && transitive:
		return "soo:" + value
	default:
		return fmt.Sprintf("0x%02x:%s", uint8(sub), value)
	}
}

// FormatASPair renders an ASN-based RT or RD in asplain. A four-octet encoding
// that carries a small ASN gets an "L" suffix, because 65000:1 and 65000L:1
// are different values on the wire and do not match each other.
func FormatASPair(asn, local uint32, fourOctet bool) string {
	suffix := ""
	if fourOctet && asn <= 0xffff {
		suffix = "L"
	}
	return strconv.FormatUint(uint64(asn), 10) + suffix + ":" + strconv.FormatUint(uint64(local), 10)
}

func hashAttributes(a *pb.Attributes) uint64 {
	a.Hash = 0
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(a)
	if err != nil {
		return 0 // Unreachable for this message; zero simply disables dedup.
	}
	return xxhash.Sum64(b)
}
