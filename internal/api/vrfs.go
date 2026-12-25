package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rtarget"
)

func (s *Server) registerVRFs(api huma.API) {
	const tag = "VRFs"
	add(api, auth.Viewer, http.MethodGet, "/vrfs", "list-vrfs", "List the VRF catalog", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.VRF]], error) {
		vs, err := s.meta.VRFs(ctx)
		return items(vs), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/vrfs", "create-vrf", "Add a VRF", tag, func(ctx context.Context, in *VRFBody) (*out[metastore.VRF], error) {
		return s.saveVRF(ctx, 0, &in.Body)
	})
	add(api, auth.Operator, http.MethodPost, "/vrfs/import", "import-vrfs", "Add or replace many VRFs by name, all or nothing", tag, s.importVRFs)
	add(api, auth.Viewer, http.MethodGet, "/vrfs/topology", "vrf-topology", "Which VRFs receive routes from which", tag, s.topology)
	add(api, auth.Viewer, http.MethodGet, "/vrfs/{id}", "get-vrf", "Get a VRF with the routers that serve it", tag, s.vrf)
	add(api, auth.Operator, http.MethodPut, "/vrfs/{id}", "update-vrf", "Change a VRF", tag, func(ctx context.Context, in *struct {
		IDInput
		VRFBody
	}) (*out[metastore.VRF], error) {
		return s.saveVRF(ctx, in.ID, &in.Body)
	})
	add(api, auth.Operator, http.MethodDelete, "/vrfs/{id}", "delete-vrf", "Delete a VRF", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteVRF(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "vrf.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
	add(api, auth.Viewer, http.MethodGet, "/route-targets", "route-targets", "Route targets seen in the network and the VRFs they belong to", tag, s.targets)
}

// IDInput names a record.
type IDInput struct {
	ID int64 `path:"id" minimum:"1"`
}

// VRFInput is the editable part of a VRF.
type VRFInput struct {
	Name        string   `json:"name" minLength:"1" maxLength:"100"`
	Description string   `json:"description,omitempty" maxLength:"1000"`
	Customer    string   `json:"customer,omitempty" maxLength:"200"`
	Import      []string `json:"import_targets" maxItems:"500" doc:"Such as 65000:100"`
	Export      []string `json:"export_targets" maxItems:"500"`
}

// VRFBody carries a VRF.
type VRFBody struct {
	Body VRFInput
}

func (v *VRFInput) record(id int64) (metastore.VRF, error) {
	r := metastore.VRF{ID: id, Name: strings.TrimSpace(v.Name), Description: v.Description, Customer: strings.TrimSpace(v.Customer)}
	if r.Name == "" || strings.ContainsAny(r.Name, "\"\n\r\t") {
		return r, huma.Error422UnprocessableEntity("A VRF name must not be blank or contain quotation marks or line breaks.")
	}
	for _, x := range []struct {
		from []string
		to   *[]string
	}{{v.Import, &r.Import}, {v.Export, &r.Export}} {
		*x.to = []string{}
		for _, t := range x.from {
			rt, err := rtarget.Parse(t)
			if err != nil {
				return r, huma.Error422UnprocessableEntity(fmt.Sprintf("VRF %s: %q is not a route target. Use a form like 65000:100.", r.Name, t))
			}
			if !slices.Contains(*x.to, rt) {
				*x.to = append(*x.to, rt)
			}
		}
	}
	return r, nil
}

func (s *Server) saveVRF(ctx context.Context, id int64, in *VRFInput) (*out[metastore.VRF], error) {
	v, err := in.record(id)
	if err != nil {
		return nil, err
	}
	saved, err := s.meta.SaveVRF(ctx, &v)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "vrf.save", saved.Name, map[string]any{"import": saved.Import, "export": saved.Export})
	return &out[metastore.VRF]{saved}, nil
}

type importIn struct {
	Body struct {
		VRFs []VRFInput `json:"vrfs" minItems:"1" maxItems:"10000"`
	}
}

type importResult struct {
	Imported int `json:"imported"`
}

func (s *Server) importVRFs(ctx context.Context, in *importIn) (*out[importResult], error) {
	vs := make([]metastore.VRF, len(in.Body.VRFs))
	names := map[string]bool{}
	for i := range in.Body.VRFs {
		v, err := in.Body.VRFs[i].record(0)
		if err != nil {
			return nil, err
		}
		if names[v.Name] {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("VRF %s is listed twice.", v.Name))
		}
		names[v.Name], vs[i] = true, v
	}
	if err := s.meta.ImportVRFs(ctx, vs); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "vrf.import", "", map[string]any{"count": len(vs)})
	return &out[importResult]{importResult{len(vs)}}, nil
}

type vrfDetail struct {
	VRF     metastore.VRF       `json:"vrf"`
	Members []routestore.Member `json:"members" doc:"Routers whose routes the VRF imports, by next hop and distinguisher"`
	Totals  routestore.Totals   `json:"totals"`
	Sources []VRFRef            `json:"sources" doc:"VRFs that export into this one"`
	Targets []VRFRef            `json:"targets" doc:"VRFs that import from this one"`
}

func (s *Server) vrf(ctx context.Context, in *IDInput) (*out[vrfDetail], error) {
	v, err := s.meta.VRF(ctx, in.ID)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	d := vrfDetail{VRF: v, Members: []routestore.Member{}, Sources: []VRFRef{}, Targets: []VRFRef{}}
	all, err := s.meta.VRFs(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	for i := range all {
		o := &all[i]
		if o.ID == v.ID {
			continue
		}
		if len(shared(o.Export, v.Import)) > 0 {
			d.Sources = append(d.Sources, VRFRef{o.ID, o.Name, o.Customer})
		}
		if len(shared(v.Export, o.Import)) > 0 {
			d.Targets = append(d.Targets, VRFRef{o.ID, o.Name, o.Customer})
		}
	}
	if len(v.Export) > 0 {
		if d.Members, err = s.routes.Members(ctx, v.Export); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	if len(v.Import) > 0 {
		if d.Totals, err = s.routes.Count(ctx, &routestore.Filter{RouteTargets: v.Import}); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	return &out[vrfDetail]{d}, nil
}

func shared(a, b []string) []string {
	both := []string{}
	for _, x := range a {
		if slices.Contains(b, x) {
			both = append(both, x)
		}
	}
	return both
}

// Edge says that one VRF imports what another exports.
type Edge struct {
	From         int64    `json:"from"`
	To           int64    `json:"to"`
	RouteTargets []string `json:"route_targets"`
}

type topologyOut struct {
	VRFs  []VRFRef `json:"vrfs"`
	Edges []Edge   `json:"edges"`
}

func (s *Server) topology(ctx context.Context, _ *empty) (*out[topologyOut], error) {
	vs, err := s.meta.VRFs(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	t := topologyOut{VRFs: make([]VRFRef, len(vs)), Edges: []Edge{}}
	importers := map[string][]int64{}
	for i := range vs {
		t.VRFs[i] = VRFRef{vs[i].ID, vs[i].Name, vs[i].Customer}
		for _, rt := range vs[i].Import {
			importers[rt] = append(importers[rt], vs[i].ID)
		}
	}
	for i := range vs {
		edges := map[int64]*Edge{}
		for _, rt := range vs[i].Export {
			for _, to := range importers[rt] {
				if to == vs[i].ID {
					continue
				}
				if edges[to] == nil {
					edges[to] = &Edge{From: vs[i].ID, To: to}
				}
				edges[to].RouteTargets = append(edges[to].RouteTargets, rt)
			}
		}
		for _, to := range slices.Sorted(maps.Keys(edges)) {
			t.Edges = append(t.Edges, *edges[to])
		}
	}
	return &out[topologyOut]{t}, nil
}

// TargetInfo is a live route target with its place in the catalog.
type TargetInfo struct {
	routestore.TargetUse
	ImportedBy []VRFRef `json:"imported_by"`
	ExportedBy []VRFRef `json:"exported_by"`
}

func (s *Server) targets(ctx context.Context, _ *empty) (*out[list[TargetInfo]], error) {
	use, err := remember(ctx, &s.cache, "targets", statsTTL, func(ctx context.Context) ([]routestore.TargetUse, error) {
		return s.routes.RouteTargets(ctx, 5000)
	})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	vs, err := s.meta.VRFs(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	imp, exp := map[string][]VRFRef{}, map[string][]VRFRef{}
	for i := range vs {
		ref := VRFRef{vs[i].ID, vs[i].Name, vs[i].Customer}
		for _, t := range vs[i].Import {
			imp[t] = append(imp[t], ref)
		}
		for _, t := range vs[i].Export {
			exp[t] = append(exp[t], ref)
		}
	}
	ts := make([]TargetInfo, len(use))
	for i, u := range use {
		ts[i] = TargetInfo{u, append([]VRFRef{}, imp[u.RouteTarget]...), append([]VRFRef{}, exp[u.RouteTarget]...)}
	}
	return items(ts), nil
}
