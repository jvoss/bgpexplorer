package api

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
)

const (
	recently = 24 * time.Hour
	restless = 20 // Changes of one route within a day that are worth a warning.
)

var tones = []string{"critical", "warning", "good", "info"}

// Public names read like "CLOUDFLARENET - Cloudflare, Inc., US".
var nameTail = regexp.MustCompile(`( - .*|, [A-Z]{2})$`)

// labels names AS numbers for use inside sentences.
func (s *Server) labels(ctx context.Context, asns ...uint32) (perspective.Label, error) {
	wanted := make([]int64, 0, len(asns))
	for _, n := range asns {
		if n != 0 {
			wanted = append(wanted, int64(n))
		}
	}
	names := map[uint32]string{}
	if len(wanted) > 0 {
		found, err := s.namesOf(ctx, wanted)
		if err != nil {
			return nil, err
		}
		for _, n := range found {
			asn := uint32(n.ASN) //nolint:gosec // came in as uint32
			name := n.Name
			if n.Source == "public" {
				name = nameTail.ReplaceAllString(name, "")
			}
			names[asn] = name
		}
	}
	return func(asn uint32) string {
		if n := names[asn]; n != "" {
			return fmt.Sprintf("%s (AS%d)", n, asn)
		}
		return fmt.Sprintf("AS%d", asn)
	}, nil
}

// answer adds what goes on with a destination, in words. Limited callers get
// only what follows from the routes they see.
func (s *Server) answer(ctx context.Context, in *ViewsInput, at *whichTable, f *perspective.Fleet) error {
	var asns []uint32
	for i := range f.Exits {
		asns = append(asns, f.Exits[i].NeighborAS)
	}
	origins := []*routestore.Route{} // One route for each origin.
	for i := range f.Paths {
		r := &f.Paths[i].Route
		_, leakers := s.authorized(r)
		asns = append(asns, leakers...)
		if !slices.ContainsFunc(origins, func(o *routestore.Route) bool { return o.OriginAS == r.OriginAS && o.NLRI == r.NLRI }) {
			origins, asns = append(origins, r), append(asns, r.OriginAS)
		}
	}
	as, err := s.labels(ctx, asns...)
	if err != nil {
		return err
	}
	f.Answer.Headline = f.Headline(as)
	var parts [5][]perspective.Point
	parts[0] = troubled(f)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { parts[1], err = s.provenance(gctx, f, origins, as); return })
	if v := scoped(ctx); v == nil || v.rule.History {
		g.Go(func() (err error) { parts[2], err = s.recent(gctx, in, at, f); return })
	}
	if scoped(ctx) == nil {
		g.Go(func() (err error) { parts[3], err = s.owners(gctx, f); return })
		if in.At.IsZero() {
			g.Go(func() (err error) { parts[4], err = s.known(gctx, f); return })
		}
	}
	if err := g.Wait(); err != nil {
		return err //nolint:wrapcheck // from the functions above
	}
	f.Answer.Points = slices.Concat(parts[:]...)
	if f.Answer.Points == nil {
		f.Answer.Points = []perspective.Point{}
	}
	slices.SortStableFunc(f.Answer.Points, func(a, b perspective.Point) int {
		return cmp.Compare(slices.Index(tones, a.Tone), slices.Index(tones, b.Tone))
	})
	return nil
}

// on makes a point part of the summary of a route.
func on(p perspective.Point, topic, brief, detail string) perspective.Point {
	p.Topic, p.Brief, p.Detail = topic, brief, detail
	return p
}

func point(tone, format string, args ...any) perspective.Point {
	return perspective.Point{Tone: tone, Text: fmt.Sprintf(format, args...)}
}

// some lists a few names of a total that can be higher.
func some(names []string, total, n int) string {
	names = names[:min(n, len(names))]
	if total > len(names) {
		return fmt.Sprintf("%s and %d more", strings.Join(names, ", "), total-len(names))
	}
	return strings.Join(names, ", ")
}

func moment(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04") + " UTC" }

func troubled(f *perspective.Fleet) []perspective.Point {
	why := map[string][]string{}
	for i := range f.Routers {
		r := &f.Routers[i]
		t := r.Trouble
		if t == "" {
			continue
		}
		if r.Basis == perspective.NoRoute {
			t = "No route, while nearly all others have one"
		}
		why[t] = append(why[t], r.Router)
	}
	ps := make([]perspective.Point, 0, len(why))
	for t, routers := range why {
		ps = append(ps, point("warning", "%s: %s.", t, some(routers, len(routers), 4)))
	}
	slices.SortFunc(ps, func(a, b perspective.Point) int { return cmp.Compare(a.Text, b.Text) })
	return ps
}

// provenance tells who originates the route and whether that is in order.
func (s *Server) provenance(ctx context.Context, f *perspective.Fleet, origins []*routestore.Route, as perspective.Label) ([]perspective.Point, error) {
	off := map[string]bool{}
	set, err := s.meta.AnomalyKinds(ctx)
	for _, k := range set {
		off[k.Kind] = !k.Enabled
	}
	const most = 3
	var ps []perspective.Point
	for _, r := range origins[:min(len(origins), most)] {
		if r.OriginAS == 0 && r.ASPath != "" {
			ps = append(ps, point("info", "%s is an aggregate. Its AS path ends in a set, so its origin is not certain.", cmp.Or(r.Prefix, r.NLRI)))
			continue
		}
		if r.OriginAS == 0 {
			ps = append(ps, on(point("info", "%s comes from inside your network.", cmp.Or(r.Prefix, r.NLRI)), "origin", "Your network", "It has no AS path"))
			continue
		}
		p := on(point("info", "%s is announced by %s.", cmp.Or(r.Prefix, r.NLRI), as(r.OriginAS)), "origin", as(r.OriginAS), "")
		if internet := r.RD == "" && strings.HasSuffix(r.Family, "-unicast"); internet && !off["rpki-invalid"] {
			switch s.origin(r).State {
			case rpki.Valid:
				p.Tone, p.Text = "good", p.Text+" The owner of the prefix authorized that (RPKI valid)."
				p.Detail = "RPKI valid"
			case rpki.Invalid:
				p.Tone, p.Text = "critical", p.Text+" The owner of the prefix did not authorize that (RPKI invalid)."
				p.Detail = "RPKI invalid: the owner did not authorize it"
			case rpki.NotFound:
				p.Text += " The owner of the prefix published nothing about who may (no ROA)."
				p.Detail = "No ROA covers it"
			case rpki.Unknown: // No RPKI data here.
			}
		}
		ps = append(ps, p)
	}
	seen := map[string]bool{}
	for i := range f.Paths {
		st, leakers := s.authorized(&f.Paths[i].Route)
		names := make([]string, len(leakers))
		for k, n := range leakers {
			names[k] = as(n)
		}
		if who := strings.Join(names, " or "); st == rpki.Invalid && !seen[who] && !off["aspa-invalid"] {
			seen[who] = true
			ps = append(ps, point("critical", "%s was not authorized to pass this route on, which looks like a leak (ASPA invalid).", who))
		}
	}
	return ps, err
}

// recent tells what the route did lately.
func (s *Server) recent(ctx context.Context, in *ViewsInput, at *whichTable, f *perspective.Fleet) ([]perspective.Point, error) {
	filter := &routestore.Filter{}
	switch {
	case in.NLRI != "":
		filter.Families, filter.NLRI, filter.RD = []string{in.Family}, in.NLRI, in.RD
	case len(f.Paths) > 0:
		r := &f.Paths[0].Route
		filter.Families, filter.NLRI, filter.RD = []string{r.Family}, r.NLRI, r.RD
		if filter.Global = r.RD == "" && r.PeerRD == ""; r.PeerRD != "" {
			filter.VRFs = []routestore.VRF{at.vrf()}
		}
	default: // It may have been here until a moment ago, as exactly this prefix.
		p, err := netip.ParsePrefix(in.Address)
		if err != nil || in.VRF != "" {
			return nil, nil //nolint:nilerr // an address is no route of its own
		}
		filter.Families, filter.NLRI, filter.Global = globalTables, p.Masked().String(), true
	}
	if in.Location != "" { // What happens elsewhere says nothing about the routers here.
		var err error
		if filter.Routers, err = s.meta.RoutersAt(ctx, in.Location); err != nil || len(filter.Routers) == 0 {
			return nil, err
		}
	}
	confine(ctx, filter)
	to := in.At
	if to.IsZero() {
		to = time.Now()
	}
	ms, err := s.routes.Moments(ctx, filter, to.Add(-recently), to, 200)
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		var since time.Time
		for i := range f.Routers {
			if !f.Routers[i].Up && f.Routers[i].Path >= 0 {
				return nil, nil // Nobody watches it, so nobody knows.
			}
			if f.Routers[i].ChangedAt.After(since) {
				since = f.Routers[i].ChangedAt
			}
		}
		if since.IsZero() {
			return nil, nil
		}
		return []perspective.Point{on(point("good", "Stable: no change since %s.", moment(since)), "stability", "Stable", "No change since "+moment(since))}, nil
	}
	m := &ms[0]
	what := "a path was announced, AS path " + cmp.Or(m.ASPath, "empty")
	if m.Kind == "withdraw" {
		what = "a path was withdrawn"
	}
	last := fmt.Sprintf("The last change was at %s: %s, on %s.", moment(m.Time), what, some(m.Names, int(m.Routers), 3)) //nolint:gosec // a count of routers
	latest := "Last at " + moment(m.Time)
	switch {
	case len(ms) >= restless:
		return []perspective.Point{on(point("warning", "Unstable: it changed %d times or more in 24 hours. %s", len(ms), last), "stability", "Unstable", fmt.Sprintf("%d changes or more in 24 hours. %s", len(ms), latest))}, nil
	case len(ms) == 1:
		return []perspective.Point{on(point("info", "One change in 24 hours. %s", last), "stability", "One change in 24 hours", latest)}, nil
	}
	return []perspective.Point{on(point("info", "%d changes in 24 hours. %s", len(ms), last), "stability", fmt.Sprintf("%d changes in 24 hours", len(ms)), latest)}, nil
}

// owners names the VRFs that a VPN route belongs to.
func (s *Server) owners(ctx context.Context, f *perspective.Fleet) ([]perspective.Point, error) {
	rs := make([]routestore.Route, 0, len(f.Paths))
	for i := range f.Paths {
		rs = append(rs, f.Paths[i].Route)
	}
	vrfs, err := s.related(ctx, rs)
	names := make([]string, 0, len(vrfs))
	for i := range vrfs {
		n := vrfs[i].Name
		if vrfs[i].Customer != "" {
			n += " (" + vrfs[i].Customer + ")"
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return nil, err
	}
	return []perspective.Point{point("info", "Its route targets belong to %s.", some(names, len(names), 4))}, err
}

// known adds open anomalies and work that goes on where the traffic passes.
func (s *Server) known(ctx context.Context, f *perspective.Fleet) ([]perspective.Point, error) {
	var ps []perspective.Point
	if len(f.Paths) > 0 {
		r := &f.Paths[0].Route
		as, err := s.meta.Anomalies(ctx, metastore.AnomalyFilter{NLRI: r.NLRI, Limit: 50})
		if err != nil {
			return nil, err
		}
		n := 0
		for i := range as {
			if a := &as[i]; a.Status != "resolved" && a.RD == r.RD && n < 3 {
				n++
				tone := a.Severity
				if !slices.Contains(tones, tone) {
					tone = "info"
				}
				ps = append(ps, point(tone, "Open anomaly since %s: %s.", moment(a.FirstSeen), strings.TrimSuffix(a.Title, ".")))
			}
		}
	}
	work, err := s.meta.Maintenance(ctx, 0)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for i := range work {
		if m := &work[i]; !m.StartsAt.After(now) && m.EndsAt.After(now) && touches(m, f) {
			ps = append(ps, point("info", "Planned work goes on until %s: %s.", moment(m.EndsAt), m.Name))
		}
	}
	return ps, nil
}

func touches(m *metastore.Maintenance, f *perspective.Fleet) bool {
	if len(m.Routers) == 0 && len(m.Locations) == 0 {
		return true
	}
	in := func(list []string, v string) bool {
		return v != "" && slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, v) })
	}
	return slices.ContainsFunc(f.Routers, func(r perspective.Summary) bool { return in(m.Routers, r.Router) || in(m.Locations, r.Location) })
}
