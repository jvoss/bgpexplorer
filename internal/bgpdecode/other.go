package bgpdecode

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
)

// Attributes without a field of their own are stored as they arrived, so that
// a later version can explain what this one cannot.
//
// The form is "type 35 [c0]: 0x0000fde8", with the flags in brackets.

func formatOther(a bgp.PathAttributeInterface) string {
	return fmt.Sprintf("type %d [%02x]: 0x%s", uint8(a.GetType()), uint8(a.GetFlags()), hex.EncodeToString(rawValue(a)))
}

// rawValue is the attribute without its header.
func rawValue(a bgp.PathAttributeInterface) []byte {
	if u, ok := a.(*bgp.PathAttributeUnknown); ok {
		return u.Value
	}
	b, err := a.Serialize()
	header := 3
	if a.GetFlags()&bgp.BGP_ATTR_FLAG_EXTENDED_LENGTH != 0 {
		header = 4
	}
	if err != nil || len(b) < header {
		return nil
	}
	return b[header:]
}

// OtherAttribute explains an attribute that has no field of its own.
type OtherAttribute struct {
	Type  uint8    `json:"type" doc:"Attribute type code"`
	Name  string   `json:"name,omitempty" doc:"Empty when the type is not known"`
	Flags []string `json:"flags" doc:"optional, transitive, partial"`
	Value string   `json:"value,omitempty" doc:"What it says, when that is understood"`
	Raw   string   `json:"raw" doc:"The value in hexadecimal"`
}

// AttributeNames names type codes from the IANA registry.
var AttributeNames = map[uint8]string{
	1: "Origin", 2: "AS path", 3: "Next hop", 4: "MED", 5: "Local preference", 6: "Atomic aggregate", 7: "Aggregator", 8: "Communities",
	9: "Originator ID", 10: "Cluster list", 14: "Reachable routes", 15: "Unreachable routes", 16: "Extended communities", 17: "AS4 path", 18: "AS4 aggregator",
	20: "Connector", 21: "AS path limit", 22: "PMSI tunnel", 23: "Tunnel encapsulation", 24: "Traffic engineering", 25: "IPv6 extended communities",
	26: "Accumulated IGP metric", 27: "PE distinguisher labels", 28: "Entropy label capability", 29: "BGP-LS", 32: "Large communities", 33: "BGPsec path",
	34: "Community container", 35: "Only to customer", 36: "Domain path", 37: "SFP", 38: "BFD discriminator", 40: "Prefix SID", 41: "BIER", 128: "Attribute set",
}

// Describe explains a stored attribute. What it does not understand is left raw.
func Describe(stored string) (o OtherAttribute) {
	o.Flags = []string{}
	head, raw, ok := strings.Cut(stored, ": 0x")
	var flags uint8
	if n, err := fmt.Sscanf(head, "type %d [%02x]", &o.Type, &flags); !ok || err != nil || n != 2 {
		o.Raw = stored
		return o
	}
	o.Raw, o.Name = raw, AttributeNames[o.Type]
	for _, f := range []struct {
		bit  uint8
		name string
	}{{uint8(bgp.BGP_ATTR_FLAG_OPTIONAL), "optional"}, {uint8(bgp.BGP_ATTR_FLAG_TRANSITIVE), "transitive"}, {uint8(bgp.BGP_ATTR_FLAG_PARTIAL), "partial"}} {
		if flags&f.bit != 0 {
			o.Flags = append(o.Flags, f.name)
		}
	}
	if b, err := hex.DecodeString(raw); err == nil {
		o.Value = explain(o.Type, flags, b)
	}
	return o
}

// explain never fails: these bytes come from any router in the world.
func explain(typ, flags uint8, b []byte) (text string) {
	defer func() {
		if recover() != nil {
			text = ""
		}
	}()
	be := binary.BigEndian
	switch {
	case typ == 21 && len(b) == 5:
		return fmt.Sprintf("at most %d, set by AS%d", b[0], be.Uint32(b[1:]))
	case typ == 23:
		return viaLibrary(typ, flags, b)
	case typ == 25 && len(b) > 0 && len(b)%20 == 0:
		var out []string
		for ; len(b) > 0; b = b[20:] {
			kind := fmt.Sprintf("0x%02x%02x", b[0], b[1])
			switch b[1] {
			case 2:
				kind = "rt"
			case 3:
				kind = "soo"
			}
			a, _ := netip.AddrFromSlice(b[2:18])
			out = append(out, fmt.Sprintf("%s:[%s]:%d", kind, a, be.Uint16(b[18:])))
		}
		return strings.Join(out, ", ")
	case typ == 35 && len(b) == 4:
		return fmt.Sprintf("AS%d marked the route as for its customers only", be.Uint32(b))
	case typ == 36:
		return domainPath(b)
	case typ == 38 && len(b) >= 5:
		return fmt.Sprintf("mode %d, discriminator %d", b[0], be.Uint32(b[1:]))
	case typ == 128 && len(b) >= 4:
		return attributeSet(b)
	}
	return ""
}

func viaLibrary(typ, flags uint8, b []byte) string {
	h := make([]byte, 0, 4+len(b))
	h = append(h, flags|uint8(bgp.BGP_ATTR_FLAG_EXTENDED_LENGTH), typ, byte(len(b)>>8), byte(len(b))) //nolint:gosec // an attribute has at most 65535 bytes
	a, err := bgp.GetPathAttribute(h)
	if err != nil || a.DecodeFromBytes(append(h, b...)) != nil {
		return ""
	}
	out, err := json.Marshal(a)
	if err != nil {
		return ""
	}
	return string(out)
}

// domainPath reads the list of VPN domains a route crossed (RFC 9012 style
// interworking): segments of seven octets for each domain.
func domainPath(b []byte) string {
	var out []string
	for len(b) > 0 {
		n := int(b[0])
		if len(b) < 1+7*n || n == 0 {
			return ""
		}
		for i := range n {
			d := b[1+7*i:]
			from := map[byte]string{0: "local", 1: "unicast", 70: "EVPN", 128: "IP VPN"}[d[6]]
			if from == "" {
				from = "SAFI " + strconv.Itoa(int(d[6]))
			}
			out = append(out, fmt.Sprintf("%d:%d (%s)", binary.BigEndian.Uint32(d), binary.BigEndian.Uint16(d[4:]), from))
		}
		b = b[1+7*n:]
	}
	return strings.Join(out, ", ")
}

// attributeSet lists what a customer's own attributes hold (RFC 6368).
func attributeSet(b []byte) string {
	out := []string{fmt.Sprintf("from AS%d", binary.BigEndian.Uint32(b))}
	for b = b[4:]; len(b) >= 3; {
		size, header := int(b[2]), 3
		if b[0]&uint8(bgp.BGP_ATTR_FLAG_EXTENDED_LENGTH) != 0 {
			if len(b) < 4 {
				return ""
			}
			size, header = int(binary.BigEndian.Uint16(b[2:])), 4
		}
		if len(b) < header+size {
			return ""
		}
		name := AttributeNames[b[1]]
		if name == "" {
			name = "type " + strconv.Itoa(int(b[1]))
		}
		v := b[header : header+size]
		if (b[1] == 4 || b[1] == 5) && size == 4 {
			name += " " + strconv.FormatUint(uint64(binary.BigEndian.Uint32(v)), 10)
		}
		out = append(out, name)
		b = b[header+size:]
	}
	return strings.Join(out, ", ")
}
