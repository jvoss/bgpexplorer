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
	add(api, auth.Viewer, http.MethodGet, "/routes/routers", "router-views", "How each router reaches a destination, and where the traffic leaves", "Routes", s.routerViews)
	add(api, auth.Viewer, http.MethodGet, "/events", "events", "Route changes, newest first", "Routes", s.events)
	add(api, auth.Viewer, http.MethodGet, "/diff", "diff", "What differs between two points in time", "Routes", s.diff)
}

// QueryInput is embedded by operations that take a search.
type QueryInput struct {
	Q      string `query:"q" maxLength:"1000" doc:"Search terms, such as 10.0.0.0/8, AS65000, rt:65000:100, vrf:NAME, peer:NAME or path:\"^65001\". All terms must match" example:"within:10.0.0.0/8 rt:65000:100"`
	Family string `query:"family" maxLength:"40" doc:"Address family"`
}

func (s *Server) filter(ctx context.Context, in *QueryInput) (*routestore.Filter, error) {
	f, err := search.Parse(in.Q, func(name string) ([]string, error) {
		v, err := s.vrfByName(ctx, name)
		return v.Import, err
	})
	if err != nil {
		return nil, err
	}
	if in.Family != "" {
		if len(f.Families) > 0 && !slices.Contains(f.Families, in.Family) {
			return nil, huma.Error422UnprocessableEntity("The search names a different address family.")
		}
		f.Families = []string{in.Family}
	}
	return f, nil
}

func (s *Server) vrfByName(ctx context.Context, name string) (metastore.VRF, error) {
	vs, err := s.meta.VRFs(ctx)
	if err != nil {
		return metastore.VRF{}, err
	}
	for _, v := range vs {
		if strings.EqualFold(v.Name, name) {
			return v, nil
		}
	}
	return metastore.VRF{}, search.ErrUnknownVRF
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
	At     time.Time `query:"at" doc:"Show routes as they were at this time. Leave out for now"`
	Cursor string    `query:"cursor" maxLength:"2000" doc:"next_cursor of the previous page"`
	Limit  int       `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type routePage struct {
	Items      []routestore.Route `json:"items"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

func (s *Server) searchRoutes(ctx context.Context, in *searchIn) (*out[routePage], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	f.At = in.At
	rs, next, err := s.routes.Routes(ctx, f, in.Cursor, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[routePage]{routePage{rs, next}}, nil
}

type countIn struct {
	QueryInput
	At time.Time `query:"at"`
}

func (s *Server) countRoutes(ctx context.Context, in *countIn) (*out[routestore.Totals], error) {
	f, err := s.filter(ctx, &in.QueryInput)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	f.At = in.At
	t, err := s.routes.Count(ctx, f)
	return &out[routestore.Totals]{t}, s.failure(ctx, err)
}

// Path is a route with its place in the ranking.
type Path struct {
	Route   routestore.Route `json:"route"`
	Verdict bestpath.Verdict `json:"verdict"`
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
		d.Paths[i] = Path{*r, verdicts[i]}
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
	VRF     string    `query:"vrf" maxLength:"100" doc:"Look only in this VRF of the catalog"`
	Router  string    `query:"router" maxLength:"100" doc:"Look only at what this router announced"`
	At      time.Time `query:"at"`
}

func (s *Server) lookup(ctx context.Context, in *lookupIn) (*out[list[Destination]], error) {
	f, err := search.Parse("lookup:"+strings.ReplaceAll(in.Address, " ", ""), nil)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	f.At, f.Router = in.At, in.Router
	vrfs, err := s.meta.VRFs(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if in.VRF != "" {
		v, err := s.vrfByName(ctx, in.VRF)
		if errors.Is(err, search.ErrUnknownVRF) {
			return nil, huma.Error404NotFound("There is no VRF with this name in the catalog.")
		}
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		if len(v.Import) == 0 {
			return items([]Destination{}), nil // A VRF that imports nothing has no routes.
		}
		f.RouteTargets = v.Import
	}
	rs, _, err := s.routes.Routes(ctx, f, "", maxPaths)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return items(s.destinations(rs, vrfs, in.VRF != "")), nil
}

// destinations groups paths by routing table entry. Inside a VRF, routes with
// different distinguishers compete for the same entry.
func (s *Server) destinations(rs []routestore.Route, vrfs []metastore.VRF, merge bool) []Destination {
	type key struct{ family, rd, nlri string }
	groups := map[key][]routestore.Route{}
	var keys []key
	for i := range rs {
		k := key{rs[i].Family, rs[i].RD, rs[i].NLRI}
		if merge {
			k = key{rs[i].Family, "", rs[i].Prefix}
		}
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], rs[i])
	}
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(cmp.Compare(a.family, b.family), cmp.Compare(a.rd, b.rd), cmp.Compare(a.nlri, b.nlri))
	})
	ds := make([]Destination, 0, len(keys))
	for _, k := range keys {
		ds = append(ds, s.destination(groups[k], vrfs))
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
	rs, _, err := s.routes.Routes(ctx, f, "", maxPaths)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if len(rs) == 0 {
		return nil, huma.Error404NotFound("No peer announced this route at that time.")
	}
	vrfs, err := s.meta.VRFs(ctx)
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

func (s *Server) events(ctx context.Context, in *eventsIn) (*out[list[routestore.Route]], error) {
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
	return items(rs), nil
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
	cs, err := s.routes.Diff(ctx, f, from, to, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return items(cs), nil
}

type viewsIn struct {
	Address string    `query:"address" maxLength:"64" doc:"IP address or prefix. Each router uses its own longest match"`
	VRF     string    `query:"vrf" maxLength:"100" doc:"Look in this VRF of the catalog instead of the global table"`
	Family  string    `query:"family" maxLength:"40" doc:"With nlri: compare one exact route instead of an address"`
	NLRI    string    `query:"nlri" maxLength:"400"`
	RD      string    `query:"rd" maxLength:"64"`
	At      time.Time `query:"at"`
}

var (
	globalTables = []string{"ipv4-unicast", "ipv6-unicast", "ipv4-labeled", "ipv6-labeled"}
	vpnTables    = []string{"vpnv4", "vpnv6", "l2vpn-evpn"}
)

func (s *Server) routerViews(ctx context.Context, in *viewsIn) (*out[perspective.Result], error) {
	f, err := s.viewFilter(ctx, in)
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	f.At = in.At
	const enough = 20000 // Covering routes times routers; far beyond real networks.
	rs, _, err := s.routes.Routes(ctx, f, "", enough)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if in.NLRI == "" && in.VRF == "" { // A monitored VRF table is not the global one.
		rs = slices.DeleteFunc(rs, func(r routestore.Route) bool { return r.PeerRD != "" })
	}
	ps, err := s.meta.Peers(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	// Only routers that exchange this kind of route can lack one.
	ps = slices.DeleteFunc(ps, func(p metastore.Peer) bool {
		return len(p.Families) > 0 && !slices.ContainsFunc(p.Families, func(x string) bool { return slices.Contains(f.Families, x) })
	})
	return &out[perspective.Result]{perspective.Build(rs, ps)}, nil
}

func (s *Server) viewFilter(ctx context.Context, in *viewsIn) (*routestore.Filter, error) {
	if in.NLRI != "" {
		if in.Family == "" || in.Address != "" {
			return nil, huma.Error422UnprocessableEntity("Send either an address, or a family and an nlri.")
		}
		return &routestore.Filter{Families: []string{in.Family}, NLRI: in.NLRI, RD: in.RD}, nil
	}
	f, err := search.Parse("covering:"+strings.ReplaceAll(in.Address, " ", ""), nil)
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
	v, err := s.vrfByName(ctx, in.VRF)
	if errors.Is(err, search.ErrUnknownVRF) || err == nil && len(v.Import) == 0 {
		return nil, huma.Error404NotFound("The catalog has no VRF with this name that imports routes.")
	}
	f.Families, f.RouteTargets = vpnTables, v.Import
	return f, err
}
