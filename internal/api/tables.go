package api

import (
	"context"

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

func names(i *metastore.Importers) VRFNames {
	n := VRFNames{VRFs: make([]string, len(i.VRFs)), VRFCount: &i.Count}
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
	out := make([]ListedRoute, len(rs))
	for i := range rs {
		out[i] = ListedRoute{rs[i], names(&is[i])}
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
	out := make([]ListedDestination, len(ds))
	for i := range ds {
		out[i] = ListedDestination{ds[i], names(&is[i])}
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
