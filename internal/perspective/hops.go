package perspective

import "github.com/jvoss/bgpexplorer/internal/metastore"

func hops(p *metastore.Peer) []string {
	out := append([]string{p.Router}, p.Addresses...)
	if p.Source == "bgp" || p.RIB == "loc-rib" {
		out = append(out, p.BGPID)
	}
	if p.Source == "bmp" && p.ASN != p.LocalASN {
		out = append(out, p.Address)
	}
	return out
}

// Owners tells which router each next hop leads to: one of its own addresses,
// or an outside neighbor on one of its links.
func Owners(peers []metastore.Peer) map[string]string {
	out := map[string]string{}
	for i := range peers {
		for _, a := range hops(&peers[i]) {
			if a = plain(a); a != "" && out[a] == "" {
				out[a] = peers[i].RouterName
			}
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
