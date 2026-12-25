// Package bestpath ranks paths the way a router would and explains why each
// one lost. It is an estimate: a collector does not know IGP costs or local
// policy, so the result says which step decided and when that step is unsure.
package bestpath

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Verdict is the outcome for one path.
type Verdict struct {
	Rank   int    `json:"rank" doc:"1 is the best path"`
	Best   bool   `json:"best"`
	Step   string `json:"step" doc:"Decision step that separated this path from the one ranked above it"`
	Reason string `json:"reason"`
}

const defaultLocalPref = 100

type step struct {
	name string
	cmp  func(a, b *routestore.Route) int // Negative when a is preferred.
	why  func(better, worse *routestore.Route) string
}

func localPref(r *routestore.Route) uint32 {
	if r.LocalPref == nil {
		return defaultLocalPref
	}
	return *r.LocalPref
}

func med(r *routestore.Route) uint32 {
	if r.MED == nil {
		return 0 // RFC 4271: missing means the lowest possible value.
	}
	return *r.MED
}

func aigp(r *routestore.Route) uint64 {
	if r.AIGP == nil {
		return ^uint64(0) // RFC 7311: a path with AIGP beats one without.
	}
	return *r.AIGP
}

func originRank(o string) int {
	switch o {
	case "igp":
		return 0
	case "egp":
		return 1
	default:
		return 2
	}
}

func firstAS(r *routestore.Route) uint32 {
	if len(r.ASPathASNs) == 0 {
		return 0
	}
	return r.ASPathASNs[0]
}

// routerID prefers ORIGINATOR_ID, as RFC 4456 requires.
func routerID(r *routestore.Route) netip.Addr {
	for _, s := range []string{r.OriginatorID, r.PeerAddr} {
		if a, err := netip.ParseAddr(s); err == nil {
			return a
		}
	}
	return netip.Addr{}
}

func peerAddr(r *routestore.Route) netip.Addr {
	a, _ := netip.ParseAddr(r.PeerAddr)
	return a
}

var steps = []step{
	{"mac-mobility", func(a, b *routestore.Route) int {
		if a.EVPNType != 2 || b.EVPNType != 2 {
			return 0
		}
		// RFC 7432 section 15: sticky first, then the highest sequence number.
		if c := cmp.Compare(b.MACSticky, a.MACSticky); c != 0 {
			return c
		}
		return cmp.Compare(mobility(b), mobility(a))
	}, func(b, w *routestore.Route) string {
		if b.MACSticky != w.MACSticky {
			return "Not a sticky MAC"
		}
		return fmt.Sprintf("Lower MAC mobility sequence (%d, best has %d)", mobility(w), mobility(b))
	}},
	{"local-preference", func(a, b *routestore.Route) int { return cmp.Compare(localPref(b), localPref(a)) },
		func(b, w *routestore.Route) string {
			return fmt.Sprintf("Lower local preference (%d, best has %d)", localPref(w), localPref(b))
		}},
	{"aigp", func(a, b *routestore.Route) int { return cmp.Compare(aigp(a), aigp(b)) },
		func(_, _ *routestore.Route) string { return "Higher or missing AIGP metric" }},
	{"as-path-length", func(a, b *routestore.Route) int { return cmp.Compare(a.ASPathLength, b.ASPathLength) },
		func(b, w *routestore.Route) string {
			return fmt.Sprintf("Longer AS path (%d, best has %d)", w.ASPathLength, b.ASPathLength)
		}},
	{"origin", func(a, b *routestore.Route) int { return cmp.Compare(originRank(a.Origin), originRank(b.Origin)) },
		func(b, w *routestore.Route) string {
			return fmt.Sprintf("Origin %s is worse than %s", w.Origin, b.Origin)
		}},
	{"med", func(a, b *routestore.Route) int {
		if firstAS(a) != firstAS(b) {
			return 0 // Comparable only between paths from the same neighbor AS.
		}
		return cmp.Compare(med(a), med(b))
	}, func(b, w *routestore.Route) string {
		return fmt.Sprintf("Higher MED (%d, best has %d)", med(w), med(b))
	}},
	{"ebgp", func(a, b *routestore.Route) int {
		x, y := external(a), external(b)
		if x == y || a.Source != "bmp" || b.Source != "bmp" {
			return 0 // Who sent it is only known for what a router received.
		}
		if x {
			return -1
		}
		return 1
	}, func(_, _ *routestore.Route) string {
		return "Learned from a router of the same AS, and a path straight from a neighbor network goes first"
	}},
	{"router-id", func(a, b *routestore.Route) int { return routerID(a).Compare(routerID(b)) },
		func(b, w *routestore.Route) string {
			return fmt.Sprintf("Higher router ID (%s, best has %s). A router would compare the IGP cost to the next hop first, which a collector cannot see", routerID(w), routerID(b))
		}},
	{"cluster-list", func(a, b *routestore.Route) int { return cmp.Compare(len(a.ClusterList), len(b.ClusterList)) },
		func(_, _ *routestore.Route) string { return "Longer cluster list" }},
	{"peer-address", func(a, b *routestore.Route) int { return peerAddr(a).Compare(peerAddr(b)) },
		func(_, _ *routestore.Route) string { return "Higher peer address" }},
}

func mobility(r *routestore.Route) uint32 {
	if r.MACMobility == nil {
		return 0
	}
	return *r.MACMobility
}

// external reports whether a neighbor network sent the path. Routers of one AS
// always tell each other a local preference; the first AS alone would not do,
// because route servers leave themselves out.
func external(r *routestore.Route) bool {
	if r.OriginatorID != "" || len(r.ASPathASNs) == 0 {
		return false
	}
	return r.ASPathASNs[0] == r.PeerAS || r.LocalPref == nil
}

func compare(a, b *routestore.Route) (int, step) {
	for _, s := range steps {
		if c := s.cmp(a, b); c != 0 {
			return c, s
		}
	}
	return 0, step{}
}

// Rank orders paths for one destination, best first, and returns a verdict for
// each. The slice is sorted in place.
//
// MED makes BGP's comparison non-transitive, so sorting pairwise can give
// answers that depend on input order. Like "deterministic MED" on routers,
// Rank first picks an order within each neighbor AS, then compares across.
func Rank(paths []routestore.Route) []Verdict {
	groups := map[uint32][]routestore.Route{}
	var keys []uint32
	for i := range paths {
		k := firstAS(&paths[i])
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], paths[i])
	}
	slices.Sort(keys)
	byRank := func(a, b routestore.Route) int { c, _ := compare(&a, &b); return c }
	for _, k := range keys {
		slices.SortStableFunc(groups[k], byRank)
	}
	// Repeatedly take the best of the group leaders.
	out := paths[:0:0]
	for len(out) < len(paths) {
		best := -1
		for i, k := range keys {
			if len(groups[k]) == 0 {
				continue
			}
			if best < 0 || byRank(groups[k][0], groups[keys[best]][0]) < 0 {
				best = i
			}
		}
		k := keys[best]
		out = append(out, groups[k][0])
		groups[k] = groups[k][1:]
	}
	copy(paths, out)

	verdicts := make([]Verdict, len(paths))
	for i := range paths {
		verdicts[i] = Verdict{Rank: i + 1, Best: i == 0, Step: "best", Reason: "Best path"}
		if i == 0 {
			continue
		}
		c, s := compare(&paths[0], &paths[i])
		if c == 0 {
			verdicts[i].Step, verdicts[i].Reason = "equal", "Equal to the best path in every step"
			continue
		}
		if c < 0 {
			verdicts[i].Step, verdicts[i].Reason = s.name, s.why(&paths[0], &paths[i])
			continue
		}
		// It would beat the best path, but lost before to another one from the
		// same neighbor AS. That happens because of MED.
		for j := i - 1; j > 0; j-- {
			if c, s := compare(&paths[j], &paths[i]); c < 0 && firstAS(&paths[j]) == firstAS(&paths[i]) {
				verdicts[i].Step = s.name
				verdicts[i].Reason = strings.ReplaceAll(s.why(&paths[j], &paths[i]), "best has", fmt.Sprintf("another path from AS%d has", firstAS(&paths[i])))
				break
			}
		}
	}
	return verdicts
}
