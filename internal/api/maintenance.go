package api

import (
	"context"
	"errors"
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
	Routers   []string  `json:"routers,omitempty" maxItems:"500" doc:"Names or addresses of routers. With neither routers nor locations, the whole network is meant"`
	Locations []string  `json:"locations,omitempty" maxItems:"100"`
	Reference string    `json:"reference,omitempty" maxLength:"100" pattern:"^[A-Za-z0-9._:-]*$" doc:"What the system that plans the work calls it, such as a ticket number. Posting the same one again changes that work instead of adding another"`
}

// MaintenanceSaved also tells what could not be found.
type MaintenanceSaved struct {
	metastore.Maintenance
	Unknown []string `json:"unknown" doc:"Routers and locations that nobody here has heard of. Alerts wait for them once they appear"`
}

const longestWork = 31 * 24 * time.Hour

func (s *Server) registerMaintenance(api huma.API) {
	const tag = "Alerts"
	add(api, auth.Viewer, http.MethodGet, "/maintenance", "maintenance", "Planned work, during which alerts wait", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.Maintenance]], error) {
		ms, err := s.meta.Maintenance(ctx, 24*time.Hour)
		return items(ms), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/maintenance", "create-maintenance", "Plan work, or change what has the same reference. Alerts about it are sent at the end if the problem is still there", tag, func(ctx context.Context, in *struct{ Body MaintenanceInput }) (*out[MaintenanceSaved], error) {
		return s.saveMaintenance(ctx, 0, &in.Body)
	})
	add(api, auth.Operator, http.MethodPut, "/maintenance/{id}", "update-maintenance", "Change planned work", tag, func(ctx context.Context, in *struct {
		IDInput
		Body MaintenanceInput
	}) (*out[MaintenanceSaved], error) {
		return s.saveMaintenance(ctx, in.ID, &in.Body)
	})
	add(api, auth.Operator, http.MethodDelete, "/maintenance/{id}", "delete-maintenance", "End or cancel planned work", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteMaintenance(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "maintenance.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
	add(api, auth.Operator, http.MethodDelete, "/maintenance/by-reference/{reference}", "delete-maintenance-by-reference", "End or cancel the work that another system planned", tag, func(ctx context.Context, in *struct {
		Reference string `path:"reference" minLength:"1" maxLength:"100"`
	}) (*empty, error) {
		if err := s.meta.DeleteMaintenanceFor(ctx, in.Reference); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "maintenance.delete", in.Reference, nil)
		return &empty{}, nil
	})
}

func (s *Server) saveMaintenance(ctx context.Context, id int64, in *MaintenanceInput) (*out[MaintenanceSaved], error) {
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
	if in.Reference != "" {
		m.Reference = &in.Reference
	}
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
	peers, err := s.meta.Peers(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	saved, err := s.meta.SaveMaintenance(ctx, &m)
	if errors.Is(err, metastore.ErrConflict) {
		return nil, huma.Error409Conflict("Other planned work has this reference.")
	}
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	unknown := []string{}
	for _, r := range m.Routers {
		if !slices.ContainsFunc(peers, func(p metastore.Peer) bool { return p.Is(r) }) {
			unknown = append(unknown, r)
		}
	}
	for _, l := range m.Locations {
		if !slices.ContainsFunc(peers, func(p metastore.Peer) bool { return p.Location == l }) {
			unknown = append(unknown, l)
		}
	}
	s.audit(ctx, "maintenance.save", m.Name, map[string]any{"starts_at": m.StartsAt, "ends_at": m.EndsAt, "routers": m.Routers, "locations": m.Locations})
	return &out[MaintenanceSaved]{MaintenanceSaved{saved, unknown}}, nil
}
