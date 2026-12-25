package bgpdecode

import "github.com/osrg/gobgp/v4/pkg/packet/bgp"

const (
	openFixed     = 10 // Version, AS, hold time, identifier and parameter length.
	reservedCap   = 255
	addPathTuple  = 4
	extendedParam = 255
)

// RelaxOpen edits the body of an OPEN in place so that ADD-PATH capabilities
// with an impossible length are ignored, as RFC 7911 asks, instead of failing
// the message. FRR sends an empty one for its Loc-RIB.
func RelaxOpen(body []byte) {
	if len(body) < openFixed+1 || body[openFixed] == extendedParam {
		return
	}
	params := body[openFixed:]
	for len(params) >= 2 && len(params) >= 2+int(params[1]) {
		if params[0] == bgp.BGP_OPT_CAPABILITY {
			relaxCapabilities(params[2 : 2+int(params[1])])
		}
		params = params[2+int(params[1]):]
	}
}

func relaxCapabilities(caps []byte) {
	for len(caps) >= 2 && len(caps) >= 2+int(caps[1]) {
		n := int(caps[1])
		if bgp.BGPCapabilityCode(caps[0]) == bgp.BGP_CAP_ADD_PATH && (n == 0 || n%addPathTuple != 0) {
			caps[0] = reservedCap
		}
		caps = caps[2+n:]
	}
}
