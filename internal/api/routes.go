package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/bestpath"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/search"
)

func (s *Server) registerRoutes(api huma.API) {
	add(api, auth.Viewer, http.MethodGet, "/routes", "search-routes", "Search routes, now or at a past time", "Routes", s.searchRoutes)
	add(api, auth.Viewer, http.MethodGet, "/routes/count", "count-routes", "Count matching routes", "Routes", s.countRoutes)
	add(api, auth.Viewer, http.MethodGet, "/routes/lookup", "lookup", "Longest-match lookup with path selection explained", "Routes", s.lookup)
	add(api, auth.Viewer, http.MethodGet, "/routes/detail", "route-detail", "All paths for one destination, ranked", "Routes", s.detail)
	add(api, auth.Viewer, http.MethodGet, "/routes/routers", "router-views", "How the routers reach a destination, and where the traffic leaves", "Routes", s.routerViews)
	add(api, auth.Viewer, http.MethodGet, "/routes/router", "router-view", "How one router decides, with every path it received", "Routes", s.routerView)
	add(api, auth.Viewer, http.MethodGet, "/routes/compare", "compare-routers", "Why two routers treat a destination differently", "Routes", s.compareRouters)
	add(api, auth.Viewer, http.MethodGet, "/routes/destinations", "search-destinations", "Search routes, one entry for each destination", "Routes", s.searchDestinations)
	add(api, auth.Viewer, http.MethodGet, "/routes/history", "route-history", "Changes grouped by what happened, however many routers took part", "Routes", s.history)
	add(api, auth.Viewer, http.MethodGet, "/search/suggestions", "suggest", "Complete the word being typed into a search", "Routes", s.suggest)
	add(api, auth.Viewer, http.MethodGet, "/events", "events", "Route changes, newest first", "Routes", s.events)
	add(api, auth.Viewer, http.MethodGet, "/routes/versions", "route-versions", "What changed on one route from version to version, however many routers took part", "Routes", s.versions)
	add(api, auth.Viewer, http.MethodGet, "/diff", "diff", "What differs between two points in time", "Routes", s.diff)
}

// QueryInput is embedded by operations that take a search.
type QueryInput struct {
	Q      string `query:"q" maxLength:"1000" doc:"Search terms, such as 10.0.0.0/8, AS65000, rt:65000:100, vrf:NAME, location:NAME, router:NAME or path:\"^65001\". All terms must match" example:"within:10.0.0.0/8 rt:65000:100"`
	Family string `query:"family" maxLength:"40" doc:"Address family"`
}

// once leaves out copies of views that several collectors record, so that a
// redundant setup gives the same answers as a simple one. Naming a collector
// asks for its own record. Changes need no such care: history has one copy.
func (s *Server) once(ctx context.Context, f *routestore.Filter, at time.Time, copies bool) error {
	if copies || f.Collector != "" || f.PeerID != "" {
		return nil
	}
	var err error
	f.Skip, err = s.standbys(ctx, at)
	return err
}

func (s *Server) standbys(ctx context.Context, at time.Time) ([]routestore.View, error) {
	cs, err := s.meta.Standbys(ctx, at)
	vs := make([]routestore.View, len(cs))
	for i, c := range cs {
		vs[i] = routestore.View(c)
	}
	return vs, err
}

func (s *Server) filter(ctx context.Context, in *QueryInput) (*routestore.Filter, error) {
	f, err := search.Parse(in.Q, s.catalog(ctx))
	if err != nil {
		return nil, err
	}
	if in.Family != "" {
		if len(f.Families) > 0 && !slices.Contains(f.Families, in.Family) {
			return nil, huma.Error422UnprocessableEntity("The search names a different address family.")
		}
		f.Families = []string{in.Family}
	}
	confine(ctx, f)
	return f, nil
}

// related returns the catalog entries that the routes' targets belong to.
func (s *Server) related(ctx context.Context, rs []routestore.Route) ([]metastore.VRF, error) {
	seen, rts := map[string]bool{}, []string{}
	for i := range rs {
		for _, t := range rs[i].RouteTargets {
			if !seen[t] {
				seen[t], rts = true, append(rts, t)
			}
		}
	}
	return s.meta.VRFsWithTargets(ctx, rts)
}

// fail passes on errors that already are responses.
func (s *Server) fail(ctx context.Context, err error) error {
	var se huma.StatusError
	if errors.As(err, &se) {
		return se
	}
	return s.failure(ctx, err)
}

type searchIn struct {
	QueryInput
	Copies bool      `query:"copies" doc:"When several collectors watch the same router, include the copy of each"`
	At     time.Time `query:"at" doc:"Show routes as they were at this time. Leave out for now"`
	Cursor string    `query:"cursor" maxLength:"2000" doc:"next_cursor of the previous page"`
	Limit  int       `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type routePage struct {
	Items      []ListedRoute `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

func (s *Server) searchRoutes(ctx context.Context, in *searchIn) (*out[routePage], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	f.At = in.At
	if err := s.once(ctx, f, in.At, in.Copies); err != nil {
		return nil, s.failure(ctx, err)
	}
	rs, next, err := s.marked(ctx, f, in.Cursor, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	ls, err := s.listRoutes(ctx, rs)
	if err != nil {
		return nil, err
	}
	return &out[routePage]{routePage{ls, next}}, nil
}

type countIn struct {
	QueryInput
	Copies bool      `query:"copies" doc:"When several collectors watch the same router, include the copy of each"`
	At     time.Time `query:"at"`
}

func (s *Server) countRoutes(ctx context.Context, in *countIn) (*out[routestore.Totals], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	f.At = in.At
	if err := s.once(ctx, f, in.At, in.Copies); err != nil {
		return nil, s.failure(ctx, err)
	}
	t, err := s.routes.Count(ctx, f)
	return &out[routestore.Totals]{t}, s.failure(ctx, err)
}

// Path is a route with its place in the ranking.
type Path struct {
	Route   routestore.Route `json:"route"`
	Verdict bestpath.Verdict `json:"verdict"`
	ASPA    rpki.State       `json:"aspa" enum:"valid,invalid,not-found,unknown" doc:"Whether the AS path agrees with what networks publish about their providers. not-found means that too few of them did"`
	Leakers []uint32         `json:"leakers,omitempty" doc:"Networks of which one should not have passed the route on, for an invalid path. One if it is certain"`
}

// Origin is the RPKI state of one origin AS.
type Origin struct {
	ASN   uint32     `json:"asn"`
	State rpki.State `json:"state" enum:"valid,invalid,not-found,unknown"`
	ROAs  []ROA      `json:"roas"`
}

// ROA is a covering authorization.
type ROA struct {
	ASN       uint32 `json:"asn"`
	Prefix    string `json:"prefix"`
	MaxLength int    `json:"max_length"`
	TA        string `json:"trust_anchor,omitempty"`
}

// VRFRef names a VRF.
type VRFRef struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Customer string `json:"customer,omitempty"`
}

// Destination is one entry of a routing table with every known path.
type Destination struct {
	Family     string   `json:"family"`
	NLRI       string   `json:"nlri"`
	Prefix     string   `json:"prefix,omitempty"`
	Table      string   `json:"table,omitempty" doc:"The VRF, as routers report it over BMP. Empty for the global table and for VPN routes"`
	RDs        []string `json:"rds" doc:"Route distinguishers of the paths"`
	Paths      []Path   `json:"paths"`
	Origins    []Origin `json:"origins"`
	ImportedBy []VRFRef `json:"imported_by" doc:"VRFs in the catalog that import a route target of the paths"`
	ExportedBy []VRFRef `json:"exported_by" doc:"VRFs in the catalog that export a route target of the paths"`
}

func (s *Server) destination(rs []routestore.Route, vrfs []metastore.VRF) Destination {
	d := Destination{Family: rs[0].Family, NLRI: rs[0].NLRI, Prefix: rs[0].Prefix, RDs: []string{}, Origins: []Origin{}, ImportedBy: []VRFRef{}, ExportedBy: []VRFRef{}}
	verdicts := bestpath.Rank(rs)
	d.Paths = make([]Path, len(rs))
	rts, seen := map[string]bool{}, map[uint32]bool{}
	for i := range rs {
		r := &rs[i]
		d.Paths[i] = Path{Route: *r, Verdict: verdicts[i]}
		d.Paths[i].ASPA, d.Paths[i].Leakers = s.authorized(r)
		if r.RD != "" && !slices.Contains(d.RDs, r.RD) {
			d.RDs = append(d.RDs, r.RD)
		}
		for _, t := range r.RouteTargets {
			rts[t] = true
		}
		if r.OriginAS != 0 && !seen[r.OriginAS] && (r.Family == "ipv4-unicast" || r.Family == "ipv6-unicast") {
			seen[r.OriginAS] = true
			d.Origins = append(d.Origins, s.origin(r))
		}
	}
	for i := range vrfs {
		v := &vrfs[i]
		has := func(t string) bool { return rts[t] }
		ref := VRFRef{v.ID, v.Name, v.Customer}
		if slices.ContainsFunc(v.Import, has) {
			d.ImportedBy = append(d.ImportedBy, ref)
		}
		if slices.ContainsFunc(v.Export, has) {
			d.ExportedBy = append(d.ExportedBy, ref)
		}
	}
	return d
}

// authorized checks an AS path of the internet table. A set in it hides who
// passed the route on.
func (s *Server) authorized(r *routestore.Route) (rpki.State, []uint32) {
	if r.RD != "" || r.ASPath == "" || strings.ContainsAny(r.ASPath, "{([") || (r.Family != "ipv4-unicast" && r.Family != "ipv6-unicast") {
		return rpki.Unknown, nil
	}
	return s.rpki.Path(r.ASPathASNs)
}

func (s *Server) origin(r *routestore.Route) Origin {
	p, _ := netip.ParsePrefix(r.Prefix) // Invalid gives an unknown state.
	st, roas := s.rpki.Validate(p, r.OriginAS)
	o := Origin{ASN: r.OriginAS, State: st, ROAs: make([]ROA, len(roas))}
	for i, x := range roas {
		o.ROAs[i] = ROA{x.ASN, x.Prefix.String(), x.MaxLength, x.TA}
	}
	return o
}

const maxPaths = 1000

type lookupIn struct {
	Address string    `query:"address" required:"true" maxLength:"64" doc:"IP address or prefix"`
	VRF     string    `query:"vrf" maxLength:"300" doc:"Look only in this VRF, of the catalog or as routers report it"`
	Router  string    `query:"router" maxLength:"100" doc:"Look only at what this router announced"`
	At      time.Time `query:"at"`
}

func (s *Server) lookup(ctx context.Context, in *lookupIn) (*out[list[Destination]], error) {
	f, err := search.Parse("lookup:"+strings.ReplaceAll(in.Address, " ", ""), search.Lookup{})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	f.At, f.Router = in.At, in.Router
	if in.VRF != "" {
		v, err := s.catalog(ctx).VRF(in.VRF)
		if errors.Is(err, search.ErrUnknownVRF) {
			return nil, huma.Error404NotFound("There is no VRF with this name.")
		}
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		f.VRFs = []routestore.VRF{v} // One that imports nothing has no routes.
	}
	if err := s.once(ctx, f, in.At, false); err != nil {
		return nil, s.failure(ctx, err)
	}
	rs, _, err := s.marked(ctx, f, "", maxPaths)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	vrfs, err := s.related(ctx, rs)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	names, err := s.tableNames(ctx, rs)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return items(s.destinations(rs, vrfs, names, in.VRF != "")), nil
}

// destinations groups paths by routing table entry. Inside a VRF, routes with
// different distinguishers compete for the same entry.
func (s *Server) destinations(rs []routestore.Route, vrfs []metastore.VRF, names tableNames, merge bool) []Destination {
	type key struct{ family, rd, nlri, table string }
	groups := map[key][]routestore.Route{}
	var keys []key
	for i := range rs {
		k := key{rs[i].Family, rs[i].RD, rs[i].NLRI, names.of(&rs[i])}
		if merge {
			k = key{rs[i].Family, "", rs[i].Prefix, ""}
		}
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], rs[i])
	}
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(cmp.Compare(a.family, b.family), cmp.Compare(a.rd, b.rd), cmp.Compare(a.nlri, b.nlri), cmp.Compare(a.table, b.table))
	})
	ds := make([]Destination, 0, len(keys))
	for _, k := range keys {
		d := s.destination(groups[k], vrfs)
		d.Table = names.of(&groups[k][0])
		ds = append(ds, d)
	}
	return ds
}

type detailIn struct {
	Family string    `query:"family" required:"true" maxLength:"40"`
	NLRI   string    `query:"nlri" required:"true" maxLength:"400"`
	RD     string    `query:"rd" maxLength:"64"`
	At     time.Time `query:"at"`
}

func (s *Server) detail(ctx context.Context, in *detailIn) (*out[Destination], error) {
	f := &routestore.Filter{Families: []string{in.Family}, NLRI: in.NLRI, RD: in.RD, At: in.At}
	if err := s.once(ctx, f, in.At, false); err != nil {
		return nil, s.failure(ctx, err)
	}
	rs, _, err := s.marked(ctx, f, "", maxPaths)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if len(rs) == 0 {
		return nil, huma.Error404NotFound("No peer announced this route at that time.")
	}
	vrfs, err := s.related(ctx, rs)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[Destination]{s.destination(rs, vrfs)}, nil
}

// RangeInput is a time range.
type RangeInput struct {
	From time.Time `query:"from" doc:"Defaults to 24 hours before the end"`
	To   time.Time `query:"to" doc:"Defaults to now"`
}

func (r *RangeInput) bounds() (from, to time.Time, err error) {
	from, to = r.From, r.To
	if to.IsZero() {
		to = time.Now()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !from.Before(to) {
		return from, to, huma.Error422UnprocessableEntity("The start of the time range must be before its end.")
	}
	return from, to, nil
}

type eventsIn struct {
	QueryInput
	RangeInput
	NLRI   string `query:"nlri" maxLength:"400" doc:"Exact route key"`
	RD     string `query:"rd" maxLength:"64"`
	Before string `query:"before" maxLength:"20" doc:"Return events older than this ID"`
	After  string `query:"after" maxLength:"20" doc:"Return events newer than this ID, to follow changes live"`
	Limit  int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

func eventID(s string) (uint64, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, huma.Error422UnprocessableEntity("The event ID is not valid.")
	}
	return n, nil
}

func (s *Server) events(ctx context.Context, in *eventsIn) (*out[list[ListedRoute]], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	if in.NLRI != "" {
		f.NLRI = in.NLRI
	}
	if in.RD != "" {
		f.RD = in.RD
	}
	from, to, err := in.bounds()
	before, err1 := eventID(in.Before)
	after, err2 := eventID(in.After)
	for _, err := range []error{err, err1, err2} {
		if err != nil {
			return nil, err
		}
	}
	rs, err := s.routes.History(ctx, f, from, to, before, after, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	ls, err := s.listRoutes(ctx, rs)
	if err != nil {
		return nil, err
	}
	return items(ls), nil
}

type versionsIn struct {
	RangeInput
	Family string `query:"family" required:"true" minLength:"1" maxLength:"40"`
	NLRI   string `query:"nlri" required:"true" minLength:"1" maxLength:"400" doc:"Exact route key"`
	RD     string `query:"rd" maxLength:"64"`
	Router string `query:"router" maxLength:"200" doc:"Only what this router knew"`
	Again  bool   `query:"again" doc:"What was sent again without a difference, instead of changes"`
	Before string `query:"before" maxLength:"41" doc:"Continue after the version with this ID"`
	Limit  int    `query:"limit" default:"50" minimum:"1" maximum:"200"`
}

// VersionInfo is a version with the route of the router that changed last.
type VersionInfo struct {
	routestore.Version
	Route  ListedRoute  `json:"route" doc:"The route after the change"`
	Before *ListedRoute `json:"before,omitempty" doc:"What there was before. Missing when nothing is known"`
}

func (s *Server) versions(ctx context.Context, in *versionsIn) (*out[list[VersionInfo]], error) {
	f := &routestore.Filter{Families: []string{in.Family}, NLRI: in.NLRI, RD: in.RD, Router: in.Router}
	confine(ctx, f)
	from, to, err := in.bounds()
	if err != nil {
		return nil, err
	}
	var before routestore.VersionID
	if in.Before != "" {
		if before, err = routestore.ParseVersionID(in.Before); err != nil {
			return nil, huma.Error422UnprocessableEntity("The version ID is not valid.")
		}
	}
	vs, err := s.routes.Versions(ctx, f, from, to, before, in.Again, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	rs := make([]routestore.Route, 0, 2*len(vs))
	for i := range vs {
		rs = append(rs, vs[i].After)
		if vs[i].Was != nil {
			rs = append(rs, *vs[i].Was)
		}
	}
	ls, err := s.listRoutes(ctx, rs)
	if err != nil {
		return nil, err
	}
	infos, at := make([]VersionInfo, len(vs)), 0
	for i := range vs {
		infos[i] = VersionInfo{Version: vs[i], Route: ls[at]}
		at++
		if vs[i].Was != nil {
			infos[i].Before = &ls[at]
			at++
		}
	}
	return items(infos), nil
}

type diffIn struct {
	QueryInput
	From  time.Time `query:"from" required:"true"`
	To    time.Time `query:"to" doc:"Defaults to now"`
	Limit int       `query:"limit" default:"500" minimum:"1" maximum:"5000"`
}

func (s *Server) diff(ctx context.Context, in *diffIn) (*out[list[routestore.Change]], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	from, to, err := (&RangeInput{in.From, in.To}).bounds()
	if err != nil {
		return nil, err
	}
	before, err := s.standbys(ctx, from)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	after, err := s.standbys(ctx, to)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	cs, err := s.routes.Diff(ctx, f, from, to, before, after, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return items(cs), nil
}

// ViewsInput names a destination in one routing table.
type ViewsInput struct {
	Address  string    `query:"address" maxLength:"64" doc:"IP address or prefix. Each router uses its own longest match"`
	VRF      string    `query:"vrf" maxLength:"300" doc:"Look in this VRF, of the catalog or as routers report it. Without it, the global table goes first, and then the only VRF that routers report with the address"`
	Location string    `query:"location" maxLength:"100" doc:"Only the routers at this location"`
	Family   string    `query:"family" maxLength:"40" doc:"With nlri: compare one exact route instead of an address"`
	NLRI     string    `query:"nlri" maxLength:"400"`
	RD       string    `query:"rd" maxLength:"64"`
	At       time.Time `query:"at"`
}

var (
	globalTables = []string{"ipv4-unicast", "ipv6-unicast", "ipv4-labeled", "ipv6-labeled"}
	vpnTables    = []string{"vpnv4", "vpnv6", "l2vpn-evpn"}
)

func (s *Server) routerViews(ctx context.Context, in *ViewsInput) (*out[FleetOut], error) {
	res, at, err := s.views(ctx, in)
	if err != nil {
		return nil, err
	}
	f := res.Fleet()
	if err := s.answer(ctx, in, at, &f); err != nil {
		return nil, s.failure(ctx, err)
	}
	o, err := s.fleetOut(ctx, res, &f)
	if err != nil {
		return nil, err
	}
	o.Table, o.Tables = at.name, at.others
	return &out[FleetOut]{*o}, nil
}

type compareIn struct {
	ViewsInput
	Router string `query:"router" required:"true" maxLength:"200" doc:"Router name"`
	With   string `query:"with" required:"true" maxLength:"200" doc:"Name of the other router"`
}

func (s *Server) compareRouters(ctx context.Context, in *compareIn) (*out[perspective.Comparison], error) {
	res, _, err := s.views(ctx, &in.ViewsInput)
	if err != nil {
		return nil, err
	}
	var pair [2]*perspective.View
	for i := range res.Routers {
		switch v := &res.Routers[i]; v.Router {
		case in.Router:
			pair[0] = v
		case in.With:
			pair[1] = v
		}
	}
	if pair[0] == nil || pair[1] == nil {
		return nil, huma.Error404NotFound("Name two different routers that carry this kind of route.")
	}
	as, err := s.labels(ctx, pair[0].Exit.NeighborAS, pair[1].Exit.NeighborAS)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[perspective.Comparison]{perspective.Compare(pair[0], pair[1], as)}, nil
}

type viewIn struct {
	ViewsInput
	Router string `query:"router" required:"true" maxLength:"200" doc:"Router name"`
}

func (s *Server) routerView(ctx context.Context, in *viewIn) (*out[perspective.View], error) {
	res, _, err := s.views(ctx, &in.ViewsInput)
	if err != nil {
		return nil, err
	}
	for i := range res.Routers {
		if res.Routers[i].Router == in.Router {
			v := res.Routers[i]
			for k := range v.Candidates {
				c := &v.Candidates[k]
				st, leakers := s.authorized(&c.Route)
				c.ASPA, c.Leakers = string(st), leakers
			}
			return &out[perspective.View]{v}, nil
		}
	}
	return nil, huma.Error404NotFound("No router has this name.")
}

func (s *Server) views(ctx context.Context, in *ViewsInput) (*perspective.Result, *whichTable, error) {
	f, err := s.viewFilter(ctx, in)
	if err != nil {
		return nil, nil, s.fail(ctx, err)
	}
	f.At = in.At
	if err := s.once(ctx, f, in.At, false); err != nil {
		return nil, nil, s.failure(ctx, err)
	}
	const enough = 200000 // Covering routes times views, for a few thousand routers.
	rs, more, err := s.marked(ctx, f, "", enough)
	if err != nil {
		return nil, nil, s.failure(ctx, err)
	}
	if more != "" { // A partial answer would blame routers for routes that were left out.
		return nil, nil, huma.Error422UnprocessableEntity("Too many routes cover this destination. Name an exact route.")
	}
	rs, at, err := s.whichTable(ctx, in, f, rs)
	if err != nil {
		return nil, nil, s.failure(ctx, err)
	}
	var ps []metastore.Peer
	if in.At.IsZero() {
		ps, err = s.meta.Peers(ctx)
	} else {
		ps, err = s.meta.PeersAt(ctx, in.At)
	}
	if err != nil {
		return nil, nil, s.failure(ctx, err)
	}
	// Only routers that exchange this kind of route can lack one.
	ps = slices.DeleteFunc(ps, func(p metastore.Peer) bool { return !at.concerns(&p, f.Families) })
	res := perspective.BuildIn(rs, ps, at.shows)
	// Of a VPN, limited callers learn only about the routers that carry it,
	// and not from an error either whether a location exists.
	if v := scoped(ctx); v != nil && (!v.rule.Global || in.VRF != "") {
		res.Known()
	}
	if in.Location != "" {
		if res.At(in.Location); len(res.Routers) == 0 {
			return nil, nil, huma.Error422UnprocessableEntity("No router that carries this kind of route is at this location.")
		}
	}
	return &res, at, nil
}

type destinationsIn struct {
	QueryInput
	Copies bool      `query:"copies" doc:"When several collectors watch the same router, include the copy of each"`
	At     time.Time `query:"at"`
	Cursor string    `query:"cursor" maxLength:"2000"`
	Limit  int       `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type destinationPage struct {
	Items      []ListedDestination `json:"items"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

func (s *Server) searchDestinations(ctx context.Context, in *destinationsIn) (*out[destinationPage], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	f.At = in.At
	if err := s.once(ctx, f, in.At, in.Copies); err != nil {
		return nil, s.failure(ctx, err)
	}
	a, err := s.away(ctx, in.At)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	f.Away = a.views()
	ds, next, err := s.routes.Destinations(ctx, f, in.Cursor, in.Limit)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	a.markAll(ds)
	ls, err := s.listDestinations(ctx, ds)
	if err != nil {
		return nil, err
	}
	return &out[destinationPage]{destinationPage{ls, next}}, nil
}

type historyIn struct {
	QueryInput
	RangeInput
	NLRI  string `query:"nlri" maxLength:"400" doc:"Exact route key"`
	RD    string `query:"rd" maxLength:"64"`
	Marks int    `query:"marks" default:"0" minimum:"0" maximum:"500" doc:"Also count the changes in this many equal intervals"`
	Limit int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type historyOut struct {
	Marks   []routestore.Mark   `json:"marks" doc:"Intervals with at least one change"`
	Moments []routestore.Moment `json:"moments" doc:"Newest first"`
}

func (s *Server) history(ctx context.Context, in *historyIn) (*out[historyOut], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	from, to, err := in.bounds()
	if err != nil {
		return nil, err
	}
	if in.NLRI != "" {
		f.NLRI, f.RD = in.NLRI, in.RD
	}
	h := historyOut{Marks: []routestore.Mark{}}
	if h.Moments, err = s.routes.Moments(ctx, f, from, to, in.Limit); err != nil {
		return nil, s.failure(ctx, err)
	}
	if in.Marks > 0 {
		if h.Marks, err = s.routes.Marks(ctx, f, from, to, in.Marks); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	return &out[historyOut]{h}, nil
}

func (s *Server) viewFilter(ctx context.Context, in *ViewsInput) (*routestore.Filter, error) {
	if v := scoped(ctx); v != nil && in.VRF != "" && v.find(in.VRF) == nil {
		return nil, huma.Error403Forbidden("Your access does not include this VRF.")
	}
	f, err := s.anyViewFilter(ctx, in)
	if err != nil {
		return nil, err
	}
	confine(ctx, f)
	return f, mayLookUp(f, in.VRF)
}

func (s *Server) anyViewFilter(ctx context.Context, in *ViewsInput) (*routestore.Filter, error) {
	if in.NLRI != "" {
		if in.Family == "" || in.Address != "" {
			return nil, huma.Error422UnprocessableEntity("Send either an address, or a family and an nlri.")
		}
		return &routestore.Filter{Families: []string{in.Family}, NLRI: in.NLRI, RD: in.RD}, nil
	}
	f, err := search.Parse("covering:"+strings.ReplaceAll(in.Address, " ", ""), search.Lookup{})
	if err != nil {
		return nil, err
	}
	want := globalTables[:0:0]
	for _, t := range globalTables { // One address has one version.
		if strings.HasPrefix(t, "ipv4") == f.Prefix.Addr().Is4() {
			want = append(want, t)
		}
	}
	f.Families = want
	if in.VRF == "" {
		return f, nil
	}
	v, err := s.catalog(ctx).VRF(in.VRF)
	if errors.Is(err, search.ErrUnknownVRF) || err == nil && len(v.Targets)+len(v.Tables) == 0 {
		return nil, huma.Error404NotFound("There is no VRF with this name that imports routes or that a router reports.")
	}
	f.Families, f.VRFs = nil, []routestore.VRF{v}
	if len(v.Targets) > 0 {
		f.Families = vpnTables
	}
	if len(v.Tables) > 0 {
		f.Families = slices.Concat(f.Families, want)
	}
	return f, err
}
