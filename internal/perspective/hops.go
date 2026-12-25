package perspective

import "github.com/jvoss/bgpexplorer/internal/metastore"

// owners tells which router has each address.
func owners(peers []metastore.Peer) map[string]string {
	out := map[string]string{}
	claim := func(addr, router string) {
		if a := plain(addr); a != "" && out[a] == "" {
			out[a] = router
		}
	}
	for i := range peers {
		p := &peers[i]
		claim(p.Router, p.RouterName)
		for _, a := range p.Addresses {
			claim(a, p.RouterName)
		}
		if p.Source == "bgp" || p.RIB == "loc-rib" {
			claim(p.BGPID, p.RouterName)
		}
	}
	return out
}

// links tells which routers have an outside neighbor on a link of theirs.
// Several do at an exchange, where the address alone does not say whose
// session the traffic uses.
func links(peers []metastore.Peer) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for i := range peers {
		if p := &peers[i]; p.Source == "bmp" && p.RIB != "loc-rib" && p.ASN != p.LocalASN {
			a := plain(p.Address)
			if out[a] == nil {
				out[a] = map[string]bool{}
			}
			out[a][p.RouterName] = true
		}
	}
	return out
}

func only(set map[string]bool) string {
	if len(set) == 1 {
		for r := range set {
			return r
		}
	}
	return ""
}

// Owners tells which router each next hop leads to: one of its own addresses,
// or an outside neighbor that only it has.
func Owners(peers []metastore.Peer) map[string]string {
	out := owners(peers)
	for a, set := range links(peers) {
		if r := only(set); r != "" && a != "" && out[a] == "" {
			out[a] = r
		}
	}
	return out
}

// Hops lists the next hops that lead to a router.
func Hops(router string, peers []metastore.Peer) []string {
	out := []string{}
	for a, name := range Owners(peers) {
		if name == router {
			out = append(out, a, "::ffff:"+a)
		}
	}
	return out
}
