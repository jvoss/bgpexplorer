package api

import (
	"context"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/monitor"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
	"github.com/jvoss/bgpexplorer/internal/sources"
)

const maxMonitors = 200

func (s *Server) registerMonitors(api huma.API) {
	const tag = "Monitors"
	add(api, auth.Viewer, http.MethodGet, "/monitors", "monitors", "List monitors with their state", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.Monitor]], error) {
		ms, err := s.meta.Monitors(ctx)
		return items(ms), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/monitors", "create-monitor", "Add a monitor", tag, func(ctx context.Context, in *MonitorBody) (*out[metastore.Monitor], error) {
		ms, err := s.meta.Monitors(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		if len(ms) >= maxMonitors {
			return nil, huma.Error422UnprocessableEntity("There are already 200 monitors. Delete one first.")
		}
		return s.saveMonitor(ctx, 0, &in.Body)
	})
	add(api, auth.Operator, http.MethodPut, "/monitors/{id}", "update-monitor", "Change a monitor. What it found before is resolved", tag, func(ctx context.Context, in *struct {
		IDInput
		MonitorBody
	}) (*out[metastore.Monitor], error) {
		return s.saveMonitor(ctx, in.ID, &in.Body)
	})
	add(api, auth.Operator, http.MethodDelete, "/monitors/{id}", "delete-monitor", "Delete a monitor", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		return s.deleted(ctx, "monitor.delete", in.ID, s.meta.DeleteMonitor(ctx, in.ID, caller(ctx).Name))
	})
	add(api, auth.Operator, http.MethodPost, "/monitors/measure", "measure", "Try out what a threshold monitor would measure now", tag, s.measure)
	add(api, auth.Viewer, http.MethodGet, "/monitors/{id}/values", "monitor-values", "What a threshold monitor measured over time", tag, s.monitorValues)

	add(api, auth.Viewer, http.MethodGet, "/monitors/{id}/updates", "monitor-updates", "What public vantage points reported about a monitor's prefixes", tag, func(ctx context.Context, in *struct {
		IDInput
		Hours int `query:"hours" default:"24" minimum:"1" maximum:"2160"`
		Limit int `query:"limit" default:"200" minimum:"1" maximum:"1000"`
	}) (*out[updatesOut], error) {
		m, err := s.meta.Monitor(ctx, in.ID)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		known, err := s.meta.MonitorNetworks(ctx, in.ID)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		of := m.Config.Prefixes
		for _, ps := range known {
			of = slices.AppendSeq(of, maps.Keys(ps))
		}
		of = sources.Outermost(of)
		of = of[:min(len(of), maxUpdatesOf)]
		now := time.Now()
		from := now.Add(-time.Duration(in.Hours) * time.Hour)
		o := updatesOut{}
		if o.Items, err = s.routes.OutsideUpdates(ctx, of, from, now.Add(time.Minute), in.Limit); err != nil {
			return nil, s.failure(ctx, err)
		}
		o.Marks, err = s.routes.OutsideMarks(ctx, of, from, now.Add(time.Minute), 120)
		return &out[updatesOut]{o}, s.failure(ctx, err)
	})

	const at = "Outside sources"
	add(api, auth.Viewer, http.MethodGet, "/sources", "sources", "List outside sources and what may be asked of them", at, s.listSources)
	// The policy decides what leaves the system, so it is up to administrators.
	add(api, auth.Admin, http.MethodPut, "/sources", "set-source-policy", "Turn outside sources on or off, and limit what they may be asked", at, s.setPolicy)
	add(api, auth.Viewer, http.MethodGet, "/lookup/prefix", "lookup-prefix", "Ask outside sources about an address or prefix", at, func(ctx context.Context, in *struct {
		Resource string `query:"resource" required:"true" maxLength:"50" doc:"Address or prefix"`
	}) (*out[list[sources.SourceAnswer]], error) {
		p, err := netip.ParsePrefix(in.Resource)
		if a, e := netip.ParseAddr(in.Resource); e == nil && a.Zone() == "" {
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("Give an address or a prefix.")
		}
		as, err := s.out.Prefix(ctx, p)
		return items(as), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/lookup/as/{asn}", "lookup-as", "Ask outside sources about an AS number", at, func(ctx context.Context, in *struct {
		ASN uint32 `path:"asn" minimum:"1"`
	}) (*out[list[sources.SourceAnswer]], error) {
		as, err := s.out.AS(ctx, in.ASN)
		return items(as), s.failure(ctx, err)
	})
}

// MonitorInput is the editable part of a monitor.
type MonitorInput struct {
	Name     string                  `json:"name" minLength:"1" maxLength:"100"`
	Enabled  bool                    `json:"enabled"`
	Kind     string                  `json:"kind" enum:"threshold,change,expect,public"`
	Severity string                  `json:"severity" enum:"info,warning,critical"`
	Config   metastore.MonitorConfig `json:"config"`
}

// MonitorBody carries a monitor.
type MonitorBody struct {
	Body MonitorInput
}

func (s *Server) saveMonitor(ctx context.Context, id int64, in *MonitorInput) (*out[metastore.Monitor], error) {
	m := metastore.Monitor{ID: id, Name: in.Name, Enabled: in.Enabled, Kind: in.Kind, Severity: in.Severity, Config: in.Config, UpdatedBy: caller(ctx).Name}
	if err := monitor.Check(&m, search.Catalog(ctx, s.meta)); err != nil {
		return nil, s.failure(ctx, err)
	}
	saved, err := s.meta.SaveMonitor(ctx, &m)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "monitor.save", saved.Name, map[string]any{"enabled": saved.Enabled, "kind": saved.Kind})
	return &out[metastore.Monitor]{saved}, nil
}

func (s *Server) measure(ctx context.Context, in *struct {
	Body struct {
		Query  string `json:"query,omitempty" maxLength:"1000"`
		Metric string `json:"metric" enum:"routes,destinations,routers,origins,as_paths,next_hops,path_length,updates"`
		Per    string `json:"per" enum:"all,router,peer,rd"`
	}
}) (*out[list[routestore.Measured]], error) {
	f, err := search.Parse(in.Body.Query, search.Catalog(ctx, s.meta))
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if f.Skip, err = s.standbys(ctx, time.Time{}); err != nil {
		return nil, s.failure(ctx, err)
	}
	vs, err := s.routes.Measure(ctx, f, routestore.Metric(in.Body.Metric), in.Body.Per, time.Now())
	return items(vs), s.failure(ctx, err)
}

func (s *Server) monitorValues(ctx context.Context, in *struct {
	IDInput
	Subject string `query:"subject" maxLength:"300" doc:"Leave empty for the eight largest"`
	Hours   int    `query:"hours" default:"24" minimum:"1" maximum:"2160"`
}) (*out[list[routestore.ValuePoint]], error) {
	now := time.Now()
	vs, err := s.routes.MonitorValues(ctx, in.ID, in.Subject, now.Add(-time.Duration(in.Hours)*time.Hour), now, 120)
	return items(vs), s.failure(ctx, err)
}

// maxUpdatesOf bounds the question for a network with very many prefixes.
const maxUpdatesOf = 200

type updatesOut struct {
	Items []sources.PublicUpdate   `json:"items"`
	Marks []routestore.OutsideMark `json:"marks" doc:"The course over time"`
}

type sourcesOut struct {
	Sources []sources.SourceInfo   `json:"sources"`
	Policy  metastore.LookupPolicy `json:"policy"`
}

func (s *Server) listSources(ctx context.Context, _ *empty) (*out[sourcesOut], error) {
	p, err := s.meta.LookupPolicy(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[sourcesOut]{sourcesOut{s.out.Sources(), p}}, nil
}

func (s *Server) setPolicy(ctx context.Context, in *struct {
	Body struct {
		AllowPrivate bool           `json:"allow_private"`
		Ranges       []netip.Prefix `json:"ranges" maxItems:"500"`
		Enabled      []string       `json:"enabled" maxItems:"50"`
	}
}) (*empty, error) {
	p := metastore.LookupPolicy{AllowPrivate: in.Body.AllowPrivate, Enabled: in.Body.Enabled}
	for _, r := range in.Body.Ranges {
		if !r.IsValid() || r.Addr().Is4In6() {
			return nil, huma.Error422UnprocessableEntity("Every range must be a prefix, for example 198.51.100.0/24.")
		}
		p.Ranges = append(p.Ranges, r.Masked())
	}
	if i := slices.IndexFunc(p.Enabled, func(n string) bool { return !s.out.Known(n) }); i >= 0 {
		return nil, huma.Error422UnprocessableEntity("There is no source called " + p.Enabled[i] + ".")
	}
	if err := s.meta.SetLookupPolicy(ctx, &p, caller(ctx).Name); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "sources.policy", "outside sources", map[string]any{"allow_private": p.AllowPrivate, "ranges": len(p.Ranges), "enabled": p.Enabled})
	return &empty{}, nil
}
