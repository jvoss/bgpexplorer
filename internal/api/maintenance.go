package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// MaintenanceInput describes planned work.
type MaintenanceInput struct {
	Name      string    `json:"name" minLength:"1" maxLength:"100"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	Routers   []string  `json:"routers" maxItems:"500" doc:"Names of routers. With neither routers nor locations, the whole network is meant"`
	Locations []string  `json:"locations" maxItems:"100"`
}

const longestWork = 31 * 24 * time.Hour

func (s *Server) registerMaintenance(api huma.API) {
	const tag = "Alerts"
	add(api, auth.Viewer, http.MethodGet, "/maintenance", "maintenance", "Planned work, during which alerts wait", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.Maintenance]], error) {
		ms, err := s.meta.Maintenance(ctx, 24*time.Hour)
		return items(ms), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/maintenance", "create-maintenance", "Plan work. Alerts about it are sent at the end if the problem is still there", tag, func(ctx context.Context, in *struct{ Body MaintenanceInput }) (*out[metastore.Maintenance], error) {
		return s.saveMaintenance(ctx, 0, &in.Body)
	})
	add(api, auth.Operator, http.MethodPut, "/maintenance/{id}", "update-maintenance", "Change planned work", tag, func(ctx context.Context, in *struct {
		IDInput
		Body MaintenanceInput
	}) (*out[metastore.Maintenance], error) {
		return s.saveMaintenance(ctx, in.ID, &in.Body)
	})
	add(api, auth.Operator, http.MethodDelete, "/maintenance/{id}", "delete-maintenance", "End or cancel planned work", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteMaintenance(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "maintenance.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
}

func (s *Server) saveMaintenance(ctx context.Context, id int64, in *MaintenanceInput) (*out[metastore.Maintenance], error) {
	clean := func(v []string) []string {
		out := []string{}
		for _, x := range v {
			if x = strings.TrimSpace(x); x != "" && !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
		return out
	}
	m := metastore.Maintenance{ID: id, Name: strings.TrimSpace(in.Name), StartsAt: in.StartsAt, EndsAt: in.EndsAt, Routers: clean(in.Routers), Locations: clean(in.Locations), CreatedBy: caller(ctx).Name}
	if err := plainName("name", m.Name); err != nil {
		return nil, err
	}
	switch length := m.EndsAt.Sub(m.StartsAt); {
	case length <= 0:
		return nil, huma.Error422UnprocessableEntity("The end has to come after the start.")
	case length > longestWork:
		return nil, huma.Error422UnprocessableEntity("Work can last 31 days at most. To stop alerts for good, turn off the rule.")
	case !m.EndsAt.After(time.Now()):
		return nil, huma.Error422UnprocessableEntity("The end is in the past.")
	}
	saved, err := s.meta.SaveMaintenance(ctx, &m)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "maintenance.save", m.Name, map[string]any{"starts_at": m.StartsAt, "ends_at": m.EndsAt, "routers": m.Routers, "locations": m.Locations})
	return &out[metastore.Maintenance]{saved}, nil
}
