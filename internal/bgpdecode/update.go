package bgpdecode

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

// Update is the decoded form of one BGP UPDATE.
type Update struct {
	Attributes *pb.Attributes // Nil when nothing is announced.
	Routes     []*pb.Route    // Withdrawals first, then announcements.
	EndOfRib   string         // Family name when this is an End-of-RIB marker.
	Malformed  string         // Set when RFC 7606 treat-as-withdraw applied.
}

// ErrSessionReset wraps decode failures that RFC 7606 does not allow a
// receiver to survive.
var ErrSessionReset = errors.New("malformed update requires session reset")

// Parse decodes an UPDATE body, applying RFC 7606 error handling: a damaged
// attribute turns the announcement into a withdrawal instead of tearing down
// the session.
func Parse(h *bgp.BGPHeader, body []byte, opt *bgp.MarshallingOption) (u *Update, err error) {
	// The parser handles attacker-controlled bytes. A panic in it must cost
	// one session, never the process.
	defer func() {
		if r := recover(); r != nil {
			u, err = nil, fmt.Errorf("%w: parser panic: %v", ErrSessionReset, r)
		}
	}()

	msg, perr := bgp.ParseBGPBody(h, body, opt)
	treatAsWithdraw := ""
	if perr != nil {
		var me *bgp.MessageError
		if !errors.As(perr, &me) || msg == nil {
			return nil, fmt.Errorf("%w: %w", ErrSessionReset, perr)
		}
		switch me.ErrorHandling {
		case bgp.ERROR_HANDLING_ATTRIBUTE_DISCARD:
		case bgp.ERROR_HANDLING_TREAT_AS_WITHDRAW:
			treatAsWithdraw = me.Error()
		default:
			return nil, fmt.Errorf("%w: %w", ErrSessionReset, perr)
		}
	}
	upd, ok := msg.Body.(*bgp.BGPUpdate)
	if !ok {
		return nil, fmt.Errorf("%w: not an UPDATE", ErrSessionReset)
	}
	u = FromUpdate(upd)
	if treatAsWithdraw != "" {
		u.Malformed = treatAsWithdraw
		u.Attributes = nil
		for _, r := range u.Routes {
			r.Withdrawn = true
		}
	}
	return u, nil
}

// FromUpdate converts a parsed UPDATE. Routes in unsupported families are
// skipped.
func FromUpdate(upd *bgp.BGPUpdate) *Update {
	out := &Update{}
	if eor, f := upd.IsEndOfRib(); eor {
		out.EndOfRib, _ = FamilyName(f)
		return out
	}

	var reach *bgp.PathAttributeMpReachNLRI
	for _, a := range upd.PathAttributes {
		switch v := a.(type) {
		case *bgp.PathAttributeMpReachNLRI:
			reach = v
		case *bgp.PathAttributeMpUnreachNLRI:
			out.add(bgp.NewFamily(v.AFI, v.SAFI), v.Value, true, "")
		}
	}
	out.add(bgp.RF_IPv4_UC, upd.WithdrawnRoutes, true, "")

	if reach == nil && len(upd.NLRI) == 0 {
		return out
	}
	nextHop := ""
	if reach != nil && reach.Nexthop.IsValid() {
		nextHop = reach.Nexthop.Unmap().String()
	}
	out.Attributes = decodeAttributes(upd.PathAttributes, nextHop)
	if reach != nil {
		out.add(bgp.NewFamily(reach.AFI, reach.SAFI), reach.Value, false, out.Attributes.GetEncapsulation())
	}
	out.add(bgp.RF_IPv4_UC, upd.NLRI, false, "")
	return out
}

func (u *Update) add(f bgp.Family, nlris []bgp.PathNLRI, withdrawn bool, encap string) {
	family, ok := FamilyName(f)
	if !ok {
		return
	}
	for _, n := range nlris {
		r := &pb.Route{Family: family, PathId: n.ID, Withdrawn: withdrawn}
		if fillNLRI(r, n.NLRI, encap) {
			u.Routes = append(u.Routes, r)
		}
	}
}

func fillNLRI(r *pb.Route, nlri bgp.NLRI, encap string) bool {
	switch v := nlri.(type) {
	case *bgp.IPAddrPrefix:
		setPrefix(r, v.Prefix)
	case *bgp.LabeledIPAddrPrefix:
		setPrefix(r, v.Prefix)
		r.Labels = v.Labels.Labels
	case *bgp.LabeledVPNIPAddrPrefix:
		setPrefix(r, v.Prefix)
		r.Labels = v.Labels.Labels
		r.Rd = FormatRD(v.RD)
	case *bgp.VPLSNLRI:
		r.Rd = FormatRD(v.RD())
		r.Nlri = fmt.Sprintf("ve:%d:%d:%d", v.VEID, v.VEBlockOffset, v.VEBlockSize)
		r.Labels = []uint32{v.LabelBlockBase}
	case *bgp.EVPNNLRI:
		return fillEVPN(r, v, encap)
	default:
		return false
	}
	return true
}

func setPrefix(r *pb.Route, p netip.Prefix) {
	r.Nlri = p.String()
	r.Addr = p.Addr().AsSlice()
	r.PrefixLen = uint32(p.Bits()) //nolint:gosec // 0..128
}

func setHost(r *pb.Route, a netip.Addr) {
	if a.IsValid() {
		r.Addr = a.AsSlice()
		r.PrefixLen = uint32(a.BitLen()) //nolint:gosec // 0..128
	}
}

// fillEVPN builds the bracketed key vendors print, which excludes the fields
// that RFC 7432 leaves out of the route key: ESI, labels and gateway.
func fillEVPN(r *pb.Route, n *bgp.EVPNNLRI, encap string) bool {
	e := &pb.Evpn{RouteType: uint32(n.RouteType)}
	r.Evpn = e
	var labels []uint32
	switch v := n.RouteTypeData.(type) {
	case *bgp.EVPNEthernetAutoDiscoveryRoute:
		r.Rd, e.Esi, e.EthernetTag = FormatRD(v.RD), FormatESI(v.ESI), v.ETag
		labels = []uint32{v.Label}
		r.Nlri = fmt.Sprintf("[1]:[%s]:[%d]", e.GetEsi(), v.ETag)
	case *bgp.EVPNMacIPAdvertisementRoute:
		r.Rd, e.Esi, e.EthernetTag = FormatRD(v.RD), FormatESI(v.ESI), v.ETag
		e.Mac = v.MacAddress.String()
		labels = v.Labels
		setHost(r, v.IPAddress)
		r.Nlri = fmt.Sprintf("[2]:[%d]:[48]:[%s]", v.ETag, e.GetMac())
		if v.IPAddress.IsValid() {
			r.Nlri += fmt.Sprintf(":[%d]:[%s]", v.IPAddress.BitLen(), v.IPAddress)
		}
	case *bgp.EVPNMulticastEthernetTagRoute:
		r.Rd, e.EthernetTag = FormatRD(v.RD), v.ETag
		setHost(r, v.IPAddress)
		r.Nlri = fmt.Sprintf("[3]:[%d]:[%d]:[%s]", v.ETag, v.IPAddress.BitLen(), v.IPAddress)
	case *bgp.EVPNEthernetSegmentRoute:
		r.Rd, e.Esi = FormatRD(v.RD), FormatESI(v.ESI)
		setHost(r, v.IPAddress)
		r.Nlri = fmt.Sprintf("[4]:[%s]:[%d]:[%s]", e.GetEsi(), v.IPAddress.BitLen(), v.IPAddress)
	case *bgp.EVPNIPPrefixRoute:
		r.Rd, e.Esi, e.EthernetTag = FormatRD(v.RD), FormatESI(v.ESI), v.ETag
		p := netip.PrefixFrom(v.IPPrefix, int(v.IPPrefixLength)).Masked()
		if !p.IsValid() {
			return false
		}
		setPrefix(r, p)
		if v.GWIPAddress.IsValid() && !v.GWIPAddress.IsUnspecified() {
			e.Gateway = v.GWIPAddress.String()
		}
		labels = []uint32{v.Label}
		r.Nlri = fmt.Sprintf("[5]:[%d]:[%d]:[%s]", v.ETag, p.Bits(), p.Addr())
	default:
		return false
	}
	if !r.GetWithdrawn() {
		r.Labels = evpnLabels(labels, encap)
	}
	return true
}

// evpnLabels interprets the 24-bit EVPN label field. RFC 8365 puts a full
// 24-bit VNI in it for overlay encapsulations; with MPLS it is a 20-bit label
// followed by three EXP bits and the bottom-of-stack bit.
func evpnLabels(raw []uint32, encap string) []uint32 {
	if len(raw) == 0 {
		return nil
	}
	switch encap {
	case encapVXLAN, encapNVGRE, encapGENEVE, encapVXLANGPE:
		return raw
	}
	out := make([]uint32, len(raw))
	for i, l := range raw {
		out[i] = l >> 4
	}
	return out
}

// FormatRD renders a route distinguisher in asplain.
func FormatRD(rd bgp.RouteDistinguisherInterface) string {
	switch v := rd.(type) {
	case nil:
		return ""
	case *bgp.RouteDistinguisherTwoOctetAS:
		return FormatASPair(uint32(v.Admin), v.Assigned, false)
	case *bgp.RouteDistinguisherFourOctetAS:
		return FormatASPair(v.Admin, uint32(v.Assigned), true)
	default:
		return rd.String()
	}
}

// FormatESI renders the ten octets of an ESI. The all-zero, single-homed ESI
// becomes an empty string.
func FormatESI(esi bgp.EthernetSegmentIdentifier) string {
	b, err := esi.Serialize()
	if err != nil {
		return ""
	}
	zero := true
	parts := make([]string, len(b))
	for i, x := range b {
		zero = zero && x == 0
		parts[i] = hex.EncodeToString([]byte{x})
	}
	if zero {
		return ""
	}
	return strings.Join(parts, ":")
}
