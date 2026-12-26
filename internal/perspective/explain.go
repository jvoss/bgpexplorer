package perspective

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jvoss/bgpexplorer/internal/bestpath"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Label names an AS in a sentence.
type Label func(asn uint32) string

func (e *Exit) name(as Label) string {
	switch e.Kind {
	case ExitNeighbor:
		return as(e.NeighborAS)
	case ExitLocal:
		return e.Router
	case ExitUnresolved:
		return "next hop " + e.NextHop
	case ExitLoop:
		return "a forwarding loop"
	}
	return "no route"
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// Headline says in one sentence how the routers reach a destination.
func (f *Fleet) Headline(as Label) string {
	total, missing := 0, 0
	routed := []*Place{}
	for i := range f.Exits {
		e := &f.Exits[i]
		total += e.Routers
		if e.Kind == ExitNoRoute {
			missing += e.Routers
		} else {
			routed = append(routed, e)
		}
	}
	if len(routed) == 0 {
		return "No router has a route to this destination."
	}
	first := routed[0]
	var s string
	switch {
	case len(routed) > 1:
		s = fmt.Sprintf("%d routers use %d different exits. The most common is %s at %s", total-missing, len(routed), first.name(as), first.Router)
	default:
		who := fmt.Sprintf("%d of %d routers", first.Routers, total)
		if missing == 0 {
			who = "All " + plural(total, "router")
		}
		if total == 1 {
			who = "The only router with a view"
		}
		does := map[string]string{ExitNeighbor: "sends traffic to %s at %s", ExitLocal: "delivers to %s", ExitLoop: "is caught in %s", ExitUnresolved: "uses %s, which no peered router owns"}[first.Kind]
		if first.Routers != 1 {
			does = strings.NewReplacer("sends", "send", "delivers", "deliver", "is caught", "are caught", "uses", "use").Replace(does)
		}
		args := []any{first.name(as)}
		if first.Kind == ExitNeighbor {
			args = append(args, first.Router)
		}
		s = who + " " + fmt.Sprintf(does, args...)
		if first.Kind == ExitUnresolved && first.NextHop == "" {
			s = who + map[bool]string{true: " does", false: " do"}[first.Routers == 1] + " not report a next hop"
		}
	}
	switch missing {
	case 0:
		return s + "."
	case 1:
		return s + ". One router has no route."
	}
	return fmt.Sprintf("%s. %d routers have no route.", s, missing)
}

// Comparison tells two routers apart.
type Comparison struct {
	Same     bool     `json:"same" doc:"Whether the traffic of both leaves in the same place"`
	Headline string   `json:"headline"`
	Reasons  []string `json:"reasons" doc:"Why they differ, the deciding one first"`
	Routers  []View   `json:"routers" doc:"Both views"`
}

// Compare explains why two routers treat a destination alike or not.
func Compare(a, b *View, as Label) Comparison {
	c := Comparison{Same: a.Exit == b.Exit, Reasons: []string{}, Routers: []View{*a, *b}}
	say := func(format string, args ...any) { c.Reasons = append(c.Reasons, fmt.Sprintf(format, args...)) }
	if c.Same {
		c.Headline = fmt.Sprintf("%s and %s send this traffic to the same place: %s.", a.Router, b.Router, a.Exit.name(as))
	} else {
		c.Headline = fmt.Sprintf("%s ends at %s, %s at %s.", a.Router, a.Exit.name(as), b.Router, b.Exit.name(as))
		if a.Exit.Kind == ExitNeighbor && b.Exit.Kind == ExitNeighbor {
			c.Headline = fmt.Sprintf("%s leaves to %s at %s, %s to %s at %s.", a.Router, as(a.Exit.NeighborAS), a.Exit.Router, b.Router, as(b.Exit.NeighborAS), b.Exit.Router)
		}
	}
	for _, v := range []*View{a, b} {
		if len(v.Selected) == 0 {
			say("%s has no route. Check what its neighbors send it, and its import policy.", v.Router)
		}
	}
	if len(a.Selected) == 0 || len(b.Selected) == 0 {
		return c
	}
	if a.Prefix != b.Prefix {
		say("They match different prefixes, %s and %s. The most specific prefix always wins, before any attribute counts.", a.Prefix, b.Prefix)
		return c
	}
	if c.Same {
		return c
	}
	p, q := &a.Selected[0], &b.Selected[0]
	if alike(p, q, nil) {
		say("Both use the same path, but the routers on the way there send the traffic on differently. Compare the traces.")
		return c
	}
	x, y := turnedDown(b, a), turnedDown(a, b)
	for _, t := range []struct {
		at   *View
		from *View
		why  string
	}{{b, a, x}, {a, b, y}} {
		if t.why != "" {
			say("%s also received the path of %s and turned it down: %s.", t.at.Router, t.from.Router, lower(t.why))
		} else if len(t.at.Candidates) > 1 {
			say("%s did not receive the path of %s.", t.at.Router, t.from.Router)
		}
	}
	both := []routestore.Route{*p, *q}
	switch v := bestpath.Rank(both)[1]; v.Step {
	case "ebgp", "router-id", "cluster-list", "peer-address", "equal":
		equal := "local preference, AS path length, origin and MED"
		if value(p.MED) != value(q.MED) {
			equal = "local preference, AS path length and origin, and MED does not count between different neighbor networks"
		}
		say("Both paths are equal in %s. A router then prefers a path from its own neighbor, and after that the nearer exit. That is normal.", equal)
	default:
		loser := a
		if alike(&both[0], p, nil) {
			loser = b
		}
		say("Side by side, the path of %s is the worse one: %s.", loser.Router, lower(v.Reason))
	}
	for _, v := range []*View{a, b} {
		if v.Basis == Advertised && len(v.Candidates) < 2 {
			say("%s reports only the path it chose. BMP on it would show what it turned down.", v.Router)
		}
	}
	return c
}

// alike reports whether two routes are the same path. The router that brought
// it in puts itself in as the next hop when it passes the path on.
func alike(a, b *routestore.Route, by []string) bool {
	return (a.NextHop == b.NextHop || slices.Contains(by, a.NextHop)) && a.RD == b.RD && slices.Equal(a.ASPathASNs, b.ASPathASNs)
}

// turnedDown returns why a router did not use the path of another, if it has it.
func turnedDown(v, other *View) string {
	for i := range v.Candidates {
		if c := &v.Candidates[i]; !c.Selected && alike(&c.Route, &other.Selected[0], other.Addresses) {
			if c.Verdict.Best {
				return "its own policy or the distance to the exit decided, which a collector cannot see"
			}
			return c.Verdict.Reason
		}
	}
	return ""
}

func lower(s string) string {
	if len(s) > 1 && s[1] >= 'a' && s[1] <= 'z' {
		return strings.ToLower(s[:1]) + s[1:]
	}
	return s
}
