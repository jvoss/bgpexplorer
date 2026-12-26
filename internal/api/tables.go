package api

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// fewVRFs is how many VRFs an answer names. A common target can be imported by
// thousands.
const fewVRFs = 3

// VRFNames tells which VRFs of the catalog a route is in.
type VRFNames struct {
	VRFs     []string `json:"vrfs" doc:"VRFs of the catalog that import the route, at most three. Limited accounts learn only of their own"`
	VRFCount *int     `json:"vrf_count,omitempty" doc:"How many import it. Left out when the route does not say, as for a withdrawal"`
	Tables   []string `json:"tables" doc:"VRFs that routers report over BMP and that have it, by name, at most three"`
}

// ListedRoute is a route with the VRFs it is in.
type ListedRoute struct {
	routestore.Route
	VRFNames
}

// ListedDestination is a destination with the VRFs it is in.
type ListedDestination struct {
	routestore.DestinationSummary
	VRFNames
}

// Membership is a VRF that a route is in, and why.
type Membership struct {
	VRFRef
	Target string `json:"target" doc:"The route target that the VRF imports"`
}

// FleetOut is how all routers reach a destination, and the VRFs it is in.
type FleetOut struct {
	perspective.Fleet
	Table    string       `json:"table,omitempty" doc:"The answer is about this VRF, as routers report it over BMP"`
	Tables   []TableUse   `json:"tables" doc:"VRFs that routers report and that have the address, at most 20. Only for an address without a VRF. When the answer has no route and this lists several, name one of them as vrf"`
	VRFs     []Membership `json:"vrfs" doc:"VRFs of the catalog that import the route, at most three. Limited accounts learn only of their own"`
	VRFCount int          `json:"vrf_count"`
}

// importers finds the VRFs for sets of route targets, among those that the
// caller may know. Everything that names VRFs of a route asks here.
func (s *Server) importers(ctx context.Context, sets [][]string) ([]metastore.Importers, error) {
	var among []int64
	v := scoped(ctx)
	if v != nil {
		among = make([]int64, len(v.vrfs))
		for i := range v.vrfs {
			among[i] = v.vrfs[i].ID
		}
	}
	is, err := s.meta.Importers(ctx, sets, among, fewVRFs)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if v != nil {
		for i := range is {
			for k := range is[i].VRFs {
				is[i].VRFs[k].Customer = ""
			}
		}
	}
	return is, nil
}

func names(i *metastore.Importers, tables []string) VRFNames {
	n := VRFNames{Tables: tables, VRFs: make([]string, len(i.VRFs)), VRFCount: &i.Count}
	for k := range i.VRFs {
		n.VRFs[k] = i.VRFs[k].Name
	}
	return n
}

// inVPN returns the targets that put a route into VRFs. On a route of the
// global table they mean nothing.
func inVPN(r *routestore.Route) []string {
	if r.RD == "" && r.PeerRD == "" {
		return nil
	}
	return r.RouteTargets
}

func (s *Server) listRoutes(ctx context.Context, rs []routestore.Route) ([]ListedRoute, error) {
	sets := make([][]string, len(rs))
	for i := range rs {
		sets[i] = inVPN(&rs[i])
	}
	is, err := s.importers(ctx, sets)
	if err != nil {
		return nil, err
	}
	called, err := s.tableNames(ctx, rs)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	out := make([]ListedRoute, len(rs))
	for i := range rs {
		in := []string{}
		if t := called.of(&rs[i]); t != "" {
			in = append(in, t)
		}
		out[i] = ListedRoute{rs[i], names(&is[i], in)}
		if rs[i].Kind == "withdraw" && len(rs[i].RouteTargets) == 0 {
			out[i].VRFCount = nil
		}
	}
	return out, nil
}

func (s *Server) listDestinations(ctx context.Context, ds []routestore.DestinationSummary) ([]ListedDestination, error) {
	sets := make([][]string, len(ds))
	for i := range ds {
		sets[i] = ds[i].Targets
	}
	is, err := s.importers(ctx, sets)
	if err != nil {
		return nil, err
	}
	var all []metastore.Table
	in := make([][]metastore.Table, len(ds))
	for i := range ds {
		for _, x := range ds[i].Reported {
			router, rd, _ := strings.Cut(x, "\n")
			in[i] = append(in[i], metastore.Table{Router: router, RD: rd})
		}
		all = append(all, in[i]...)
	}
	called, err := s.meta.NamesOfTables(ctx, distinct(all))
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	out := make([]ListedDestination, len(ds))
	for i := range ds {
		ts := make([]string, len(in[i]))
		for k, t := range in[i] {
			ts[k] = called[t]
		}
		ts = distinct(ts)
		slices.Sort(ts)
		out[i] = ListedDestination{ds[i], names(&is[i], ts[:min(len(ts), fewVRFs)])}
	}
	return out, nil
}

// fleetOut adds the VRFs. A fleet keeps one path for each router, which can have
// the route in several VRFs, so the targets come from the whole result.
func (s *Server) fleetOut(ctx context.Context, res *perspective.Result, f *perspective.Fleet) (*FleetOut, error) {
	seen, targets := map[string]bool{}, []string{}
	note := func(r *routestore.Route) {
		for _, t := range inVPN(r) {
			if !seen[t] {
				seen[t], targets = true, append(targets, t)
			}
		}
	}
	for i := range res.Routers {
		v := &res.Routers[i]
		for k := range v.Selected {
			note(&v.Selected[k])
		}
		for k := range v.Candidates {
			note(&v.Candidates[k].Route)
		}
	}
	is, err := s.importers(ctx, [][]string{targets})
	if err != nil {
		return nil, err
	}
	o := &FleetOut{Fleet: *f, VRFs: make([]Membership, len(is[0].VRFs)), VRFCount: is[0].Count}
	for i, v := range is[0].VRFs {
		o.VRFs[i] = Membership{VRFRef{v.ID, v.Name, v.Customer}, v.Target}
	}
	return o, nil
}

// TableUse is a VRF that routers report over BMP and that has an address.
type TableUse struct {
	Name    string `json:"name" doc:"What the routers call it. Without a name its distinguisher, with the router where only that knows the number"`
	Prefix  string `json:"prefix" doc:"The longest match there"`
	Routers int    `json:"routers"`
}

const manyTables = 20

// tableNames says what the VRFs that routers report are called.
type tableNames map[metastore.Table]string

func (n tableNames) of(r *routestore.Route) string {
	return n[metastore.Table{Router: r.RouterName, RD: r.PeerRD}]
}

func (s *Server) tableNames(ctx context.Context, rs []routestore.Route) (tableNames, error) {
	var ts []metastore.Table
	for i := range rs {
		if rs[i].PeerRD != "" {
			ts = append(ts, metastore.Table{Router: rs[i].RouterName, RD: rs[i].PeerRD})
		}
	}
	return s.meta.NamesOfTables(ctx, distinct(ts))
}

func distinct[T comparable](vs []T) []T {
	seen, out := make(map[T]bool, len(vs)), make([]T, 0, len(vs))
	for _, v := range vs {
		if !seen[v] {
			seen[v], out = true, append(out, v)
		}
	}
	return out
}

// whichTable is the routing table that an answer is about.
type whichTable struct {
	name    string // Of a VRF that routers report.
	others  []TableUse
	tables  map[metastore.Table]bool
	routers map[string]bool // Those that report it.
	targets bool            // It also has VPN routes.
}

func (w *whichTable) in(ts []routestore.Table) {
	w.tables, w.routers = map[metastore.Table]bool{}, map[string]bool{}
	for _, t := range ts {
		w.tables[metastore.Table(t)], w.routers[t.Router] = true, true
	}
}

// vrf is what finds the routes of these tables.
func (w *whichTable) vrf() routestore.VRF {
	v := routestore.VRF{}
	for t := range w.tables {
		v.Tables = append(v.Tables, routestore.Table(t))
	}
	return v
}

// shows reports whether a peer shows the table itself.
func (w *whichTable) shows(p *metastore.Peer) bool {
	if w.routers[p.RouterName] {
		return w.tables[metastore.Table{Router: p.RouterName, RD: p.VRFRD}]
	}
	return p.VRFRD == ""
}

// concerns reports whether the answer is about the router of a peer. Only one
// that exchanges this kind of route can lack one.
func (w *whichTable) concerns(p *metastore.Peer, families []string) bool {
	if w.routers[p.RouterName] {
		return true
	}
	if w.tables != nil && !w.targets {
		return false
	}
	if w.targets { // Those of the global table came with the reported tables.
		families = vpnTables
	}
	return len(p.Families) == 0 || slices.ContainsFunc(p.Families, func(x string) bool { return slices.Contains(families, x) })
}

// whichTable settles on one table and keeps only its routes. An address can
// mean something else in each, so an answer never mixes them. Who names none
// means the global one. If that has no route while a single VRF does, as on
// routers that keep the internet in one, there is no doubt either.
func (s *Server) whichTable(ctx context.Context, in *ViewsInput, f *routestore.Filter, rs []routestore.Route) ([]routestore.Route, *whichTable, error) {
	w := &whichTable{others: []TableUse{}}
	if in.VRF != "" && len(f.VRFs) == 1 {
		v := &f.VRFs[0]
		if w.targets = len(v.Targets) > 0; len(v.Tables) > 0 {
			w.in(v.Tables)
			if !w.targets {
				names, err := s.meta.NamesOfTables(ctx, []metastore.Table{metastore.Table(v.Tables[0])})
				w.name = names[metastore.Table(v.Tables[0])]
				return rs, w, err
			}
		}
		return rs, w, nil
	}
	if in.NLRI != "" { // Of one exact route, a list has shown every table that has it.
		return rs, w, nil
	}
	names, err := s.tableNames(ctx, rs)
	if err != nil {
		return nil, nil, err
	}
	type use struct {
		length  uint8
		prefix  string
		routers map[string]bool
	}
	uses, global := map[string]*use{}, false
	for i := range rs {
		r := &rs[i]
		if r.PeerRD == "" {
			global = true
			continue
		}
		u := uses[names.of(r)]
		if u == nil {
			u = &use{routers: map[string]bool{}}
			uses[names.of(r)] = u
		}
		if u.routers[r.RouterName] = true; u.prefix == "" || r.PrefixLen > u.length {
			u.length, u.prefix = r.PrefixLen, r.Prefix
		}
	}
	for name, u := range uses {
		w.others = append(w.others, TableUse{name, u.prefix, len(u.routers)})
	}
	slices.SortFunc(w.others, func(a, b TableUse) int { return cmp.Or(cmp.Compare(b.Routers, a.Routers), cmp.Compare(a.Name, b.Name)) })
	if !global && len(w.others) == 1 {
		w.name = w.others[0].Name
		ts, err := s.meta.TablesNamed(ctx, w.name)
		if err != nil {
			return nil, nil, err
		}
		tables := make([]routestore.Table, len(ts))
		for i, t := range ts {
			tables[i] = routestore.Table(t)
		}
		w.in(tables)
		return rs, w, nil
	}
	w.others = w.others[:min(len(w.others), manyTables)]
	return slices.DeleteFunc(rs, func(r routestore.Route) bool { return r.PeerRD != "" }), w, nil
}
