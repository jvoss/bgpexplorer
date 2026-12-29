package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rtarget"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

func (s *Server) registerVRFs(api huma.API) {
	const tag = "VRFs"
	add(api, auth.Viewer, http.MethodGet, "/vrfs", "list-vrfs", "Search the VRF catalog", tag, s.listVRFs)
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
	add(api, auth.Viewer, http.MethodGet, "/reported-vrfs", "reported-vrfs", "VRFs that routers report over BMP", tag, s.reportedVRFs)
	add(api, auth.Admin, http.MethodPut, "/reported-vrfs", "open-reported-vrf", "Let guests see a VRF that routers report, or close it", tag, s.openVRF)
	add(api, auth.Operator, http.MethodDelete, "/reported-vrfs", "remove-reported-vrf", "Forget a VRF on the routers that do not report it any more. It comes back if they do", tag, s.removeReported)
	add(api, auth.Viewer, http.MethodGet, "/route-targets", "route-targets", "Route targets seen in the network and the VRFs they belong to", tag, s.targets)
}

type vrfsIn struct {
	Q     string `query:"q" maxLength:"200" doc:"Text in the name, customer, description or a route target"`
	After string `query:"after" maxLength:"100" doc:"Continue after this name"`
	Limit int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type vrfPage struct {
	Items []metastore.VRF `json:"items"`
	Total int             `json:"total" doc:"Matches in all"`
}

func (s *Server) listVRFs(ctx context.Context, in *vrfsIn) (*out[vrfPage], error) {
	q := strings.TrimSpace(in.Q)
	vs, err := s.meta.FindVRFs(ctx, q, in.After, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	n, err := s.meta.CountVRFs(ctx, q)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[vrfPage]{vrfPage{append([]metastore.VRF{}, vs...), n}}, nil
}

type reportedIn struct {
	Q     string `query:"q" maxLength:"200" doc:"Text in the name"`
	After string `query:"after" maxLength:"300" doc:"Continue after this name"`
	Limit int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type reportedPage struct {
	Items []metastore.OpenVRF `json:"items"`
	Total int                 `json:"total" doc:"Matches in all"`
}

func (s *Server) reportedVRFs(ctx context.Context, in *reportedIn) (*out[reportedPage], error) {
	vs, n, err := s.meta.ReportedVRFs(ctx, strings.TrimSpace(in.Q), in.After, in.Limit)
	return &out[reportedPage]{reportedPage{append([]metastore.OpenVRF{}, vs...), n}}, s.failure(ctx, err)
}

type openVRFIn struct {
	Body struct {
		Name   string `json:"name" minLength:"1" maxLength:"300"`
		Guests bool   `json:"guests" doc:"Whether guests may see it. It counts for every router that has a VRF of this name"`
	}
}

func (s *Server) openVRF(ctx context.Context, in *openVRFIn) (*empty, error) {
	if err := s.meta.OpenToGuests(ctx, in.Body.Name, in.Body.Guests, caller(ctx).Name); errors.Is(err, metastore.ErrNotFound) {
		return nil, huma.Error404NotFound("No router reports a VRF by this name. One that has only a number cannot be opened, because the number can mean another VRF later.")
	} else if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "reported-vrf.guests", in.Body.Name, map[string]any{"guests": in.Body.Guests})
	return &empty{}, nil
}

func (s *Server) removeReported(ctx context.Context, in *struct {
	Name string `query:"name" required:"true" minLength:"1" maxLength:"300"`
}) (*out[removed], error) {
	n, err := s.meta.RemoveReported(ctx, in.Name, caller(ctx).Name)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if n == 0 {
		return nil, huma.Error409Conflict("Nothing to remove. The routers still report this VRF, or its routes are not withdrawn yet. Try again in a few minutes.")
	}
	s.audit(ctx, "reported-vrf.remove", in.Name, map[string]any{"sessions": n})
	return &out[removed]{removed{n}}, nil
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
	Members []routestore.Member `json:"members" doc:"Where the VRF lives: next hops and distinguishers that export its targets"`
	Totals  routestore.Totals   `json:"totals" doc:"Routes the VRF imports"`
	Sources []VRFRef            `json:"sources" doc:"VRFs that export into this one"`
	Targets []VRFRef            `json:"targets" doc:"VRFs that import from this one"`
}

func (s *Server) vrf(ctx context.Context, in *IDInput) (*out[vrfDetail], error) {
	v, err := s.meta.VRF(ctx, in.ID)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	d := vrfDetail{VRF: v, Members: []routestore.Member{}, Sources: []VRFRef{}, Targets: []VRFRef{}}
	all, err := s.meta.VRFsWithTargets(ctx, append(slices.Clone(v.Import), v.Export...))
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
		f := &routestore.Filter{RouteTargets: v.Import}
		if err = s.once(ctx, f, time.Time{}, false); err != nil {
			return nil, s.failure(ctx, err)
		}
		if d.Totals, err = s.routes.Count(ctx, f); err != nil {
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
	Total int      `json:"total" doc:"VRFs that match, of which vrfs holds the first"`
}

func (s *Server) topology(ctx context.Context, in *struct {
	Q     string `query:"q" maxLength:"200" doc:"Text in the name, customer, description or a route target"`
	Limit int    `query:"limit" default:"40" minimum:"1" maximum:"500"`
}) (*out[topologyOut], error) {
	q := strings.TrimSpace(in.Q)
	vs, err := s.meta.FindVRFs(ctx, q, "", in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	n, err := s.meta.CountVRFs(ctx, q)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	t := topologyOut{VRFs: make([]VRFRef, len(vs)), Edges: []Edge{}, Total: n}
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

type targetsIn struct {
	Q       string `query:"q" maxLength:"100" doc:"Part of a route target"`
	Unknown bool   `query:"unknown" doc:"Only targets that the catalog lacks"`
	Offset  int    `query:"offset" minimum:"0" maximum:"200000"`
	Limit   int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type targetPage struct {
	Items   []TargetInfo `json:"items"`
	Total   int          `json:"total" doc:"Matches in all"`
	At      time.Time    `json:"counted_at" doc:"When this was counted"`
	Unknown int          `json:"unknown" doc:"Targets in the network that the catalog lacks"`
}

func (s *Server) targets(ctx context.Context, in *targetsIn) (*out[targetPage], error) {
	use, err := prepared(ctx, s, summary.Targets, func(ctx context.Context) ([]routestore.TargetUse, error) {
		return s.routes.RouteTargets(ctx, routestore.AllTargets)
	})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	known, err := s.meta.KnownTargets(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	page := targetPage{Items: []TargetInfo{}, At: use.At}
	rts := []string{}
	for _, u := range use.Value {
		if !known[u.RouteTarget] {
			page.Unknown++
		} else if in.Unknown {
			continue
		}
		if !strings.Contains(u.RouteTarget, strings.TrimSpace(in.Q)) {
			continue
		}
		if page.Total++; page.Total > in.Offset && len(page.Items) < in.Limit {
			page.Items = append(page.Items, TargetInfo{TargetUse: u, ImportedBy: []VRFRef{}, ExportedBy: []VRFRef{}})
			rts = append(rts, u.RouteTarget)
		}
	}
	vs, err := s.meta.VRFsWithTargets(ctx, rts)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	for i := range page.Items {
		t := &page.Items[i]
		for j := range vs {
			ref := VRFRef{vs[j].ID, vs[j].Name, vs[j].Customer}
			if slices.Contains(vs[j].Import, t.RouteTarget) {
				t.ImportedBy = append(t.ImportedBy, ref)
			}
			if slices.Contains(vs[j].Export, t.RouteTarget) {
				t.ExportedBy = append(t.ExportedBy, ref)
			}
		}
	}
	return &out[targetPage]{page}, nil
}
