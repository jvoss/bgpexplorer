package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/collector"
	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

func (s *Server) registerNeighbors(api huma.API) {
	const tag = "Collectors"
	add(api, auth.Viewer, http.MethodGet, "/neighbors", "neighbors", "List the routers and ranges that collectors accept", tag, s.neighbors)
	add(api, auth.Operator, http.MethodPost, "/neighbors", "create-neighbor", "Accept a router, or any router in a range", tag, func(ctx context.Context, in *neighborBody) (*out[metastore.Neighbor], error) {
		return s.saveNeighbor(ctx, 0, &in.Body)
	})
	add(api, auth.Operator, http.MethodPost, "/neighbors/import", "import-neighbors", "Add or replace many neighbors by address, all or nothing", tag, s.importNeighbors)
	add(api, auth.Operator, http.MethodPut, "/neighbors/{id}", "update-neighbor", "Change a neighbor. Only its own sessions can be affected", tag, func(ctx context.Context, in *struct {
		IDInput
		neighborBody
	}) (*out[metastore.Neighbor], error) {
		return s.saveNeighbor(ctx, in.ID, &in.Body)
	})
	add(api, auth.Operator, http.MethodDelete, "/neighbors/{id}", "delete-neighbor", "Stop accepting a neighbor, which ends its sessions", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteNeighbor(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "neighbor.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
	add(api, auth.Viewer, http.MethodGet, "/locations", "locations", "List locations and the addresses their routers connect from", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.Location]], error) {
		ls, err := s.meta.Locations(ctx)
		return items(ls), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/locations", "create-location", "Add a location", tag, func(ctx context.Context, in *locationBody) (*empty, error) {
		return s.saveLocations(ctx, 0, []LocationInput{in.Body}, false)
	})
	add(api, auth.Operator, http.MethodPost, "/locations/import", "import-locations", "Add or replace many locations by name, all or nothing", tag, func(ctx context.Context, in *struct {
		Body struct {
			Locations []LocationInput `json:"locations" minItems:"1" maxItems:"10000"`
		}
	}) (*empty, error) {
		return s.saveLocations(ctx, 0, in.Body.Locations, true)
	})
	add(api, auth.Operator, http.MethodPut, "/locations/{id}", "update-location", "Change a location. Sessions stay up", tag, func(ctx context.Context, in *struct {
		IDInput
		locationBody
	}) (*empty, error) {
		return s.saveLocations(ctx, in.ID, []LocationInput{in.Body}, false)
	})
	add(api, auth.Operator, http.MethodDelete, "/locations/{id}", "delete-location", "Delete a location. Sessions stay up", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteLocation(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "location.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
}

// NeighborInfo is an entry with how many routers use it.
type NeighborInfo struct {
	metastore.Neighbor
	Routers   int `json:"routers" doc:"Routers that have connected under this entry"`
	RoutersUp int `json:"routers_up"`
}

func (s *Server) neighbors(ctx context.Context, _ *empty) (*out[list[NeighborInfo]], error) {
	ns, err := s.meta.Neighbors(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	ps, err := s.meta.Peers(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return items(countRouters(ns, ps)), nil
}

// countRouters finds the entry each router connected under: the most specific
// one on its collector.
func countRouters(ns []metastore.Neighbor, ps []metastore.Peer) []NeighborInfo {
	infos := make([]NeighborInfo, len(ns))
	ranges := make([]netip.Prefix, len(ns))
	for i := range ns {
		infos[i].Neighbor = ns[i]
		if p, err := netip.ParsePrefix(ns[i].Address); err == nil {
			ranges[i] = p
		} else if a, err := netip.ParseAddr(ns[i].Address); err == nil {
			ranges[i] = netip.PrefixFrom(a, a.BitLen())
		}
	}
	type router struct{ protocol, address string }
	up := map[router]bool{}
	entry := map[router]int{}
	for i := range ps {
		p := &ps[i]
		r := router{p.Source, p.Router}
		up[r] = up[r] || p.Up
		a, err := netip.ParseAddr(p.Router)
		if _, done := entry[r]; done || err != nil {
			continue
		}
		best := -1
		for j := range ns {
			n := &ns[j]
			if n.Enabled && n.Protocol == p.Source && ranges[j].Contains(a) && (len(n.Collectors) == 0 || slices.Contains(n.Collectors, p.Collector)) &&
				(best < 0 || ranges[j].Bits() > ranges[best].Bits()) {
				best = j
			}
		}
		if best >= 0 {
			entry[r] = best
		}
	}
	for r, i := range entry {
		infos[i].Routers++
		if up[r] {
			infos[i].RoutersUp++
		}
	}
	return infos
}

// NeighborInput is the editable part of a neighbor.
type NeighborInput struct {
	Protocol    string   `json:"protocol,omitempty" enum:"bgp,bmp" default:"bgp"`
	Name        string   `json:"name,omitempty" maxLength:"100" doc:"Routers in a range name themselves, by the hostname capability or BMP"`
	Description string   `json:"description,omitempty" maxLength:"500"`
	Address     string   `json:"address" minLength:"1" maxLength:"64" doc:"An address, or a range such as 10.1.0.0/16 that any router may connect from. The most specific entry applies"`
	Location    string   `json:"location,omitempty" maxLength:"100" doc:"Left empty, the locations' ranges decide"`
	Collectors  []string `json:"collectors,omitempty" maxItems:"200" doc:"Collectors that accept it. Empty means all of them"`
	Enabled     *bool    `json:"enabled,omitempty" doc:"Defaults to true"`
	ASN         uint32   `json:"asn,omitempty" doc:"0 accepts any"`
	LocalASN    uint32   `json:"local_asn,omitempty" doc:"0 uses the collector's"`
	Password    *string  `json:"password,omitempty" maxLength:"80" doc:"TCP MD5. Never shown again. Left out, it stays as it is; empty removes it"`
	Families    []string `json:"families,omitempty" maxItems:"20" doc:"Empty means all of them"`
	Addresses   []string `json:"addresses,omitempty" maxItems:"50" doc:"Loopbacks and other next hops of the router"`
	AddPath     bool     `json:"add_path,omitempty"`
	HoldTime    int      `json:"hold_time,omitempty" minimum:"0" maximum:"65535" doc:"Seconds, 0 for the default"`
	Connect     bool     `json:"connect,omitempty" doc:"The collector opens the session. Not for ranges"`
	Port        int      `json:"port,omitempty" minimum:"0" maximum:"65535"`
	TTLSecurity int      `json:"ttl_security,omitempty" minimum:"0" maximum:"254" doc:"Hops, 0 for off"`
}

type neighborBody struct {
	Body NeighborInput
}

func trimmed(in []string) []string {
	out := []string{}
	for _, x := range in {
		if x = strings.TrimSpace(x); x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func plainName(what, name string) error {
	if strings.ContainsAny(name, "\"\n\r\t") {
		return huma.Error422UnprocessableEntity("The " + what + " must not contain quotation marks or line breaks.")
	}
	return nil
}

func (s *Server) neighborRecord(id int64, in *NeighborInput) (metastore.Neighbor, error) {
	n := metastore.Neighbor{ID: id, Protocol: in.Protocol, Name: strings.TrimSpace(in.Name), Description: strings.TrimSpace(in.Description), Location: strings.TrimSpace(in.Location),
		Collectors: trimmed(in.Collectors), Enabled: in.Enabled == nil || *in.Enabled, ASN: int64(in.ASN), LocalASN: int64(in.LocalASN), Families: trimmed(in.Families),
		Addresses: trimmed(in.Addresses), AddPath: in.AddPath, HoldTime: in.HoldTime, Connect: in.Connect, Port: in.Port, TTLSecurity: in.TTLSecurity}
	for what, text := range map[string]string{"name": n.Name, "location": n.Location} {
		if err := plainName(what, text); err != nil {
			return n, err
		}
	}
	if n.Protocol == "" {
		n.Protocol = "bgp"
	}
	var err error
	if n.Address, err = collector.Range(in.Address); err != nil {
		return n, huma.Error422UnprocessableEntity(fmt.Sprintf("%q is neither an IP address nor a range such as 10.1.0.0/16.", in.Address))
	}
	if err := collector.CheckNeighbor(ingest.Message(&n)); err != nil {
		return n, huma.Error422UnprocessableEntity(fmt.Sprintf("%s: %s.", n.Address, err))
	}
	if in.Password != nil {
		n.Password = []byte{}
		if *in.Password != "" {
			if n.Password, err = s.box.SealText(ingest.PasswordPurpose, *in.Password); err != nil {
				return n, huma.Error409Conflict("Session passwords need BGPX_SECRET_KEY to be set on the server.")
			}
		}
	}
	return n, nil
}

func (s *Server) saveNeighbor(ctx context.Context, id int64, in *NeighborInput) (*out[metastore.Neighbor], error) {
	saved, err := s.storeNeighbors(ctx, id, []NeighborInput{*in}, false)
	if err != nil {
		return nil, err
	}
	n := &saved[0]
	s.audit(ctx, "neighbor.save", n.Address, map[string]any{"name": n.Name, "protocol": n.Protocol, "collectors": n.Collectors, "enabled": n.Enabled, "password_changed": in.Password != nil})
	return &out[metastore.Neighbor]{*n}, nil
}

func (s *Server) importNeighbors(ctx context.Context, in *struct {
	Body struct {
		Neighbors []NeighborInput `json:"neighbors" minItems:"1" maxItems:"5000"`
	}
}) (*out[list[metastore.Neighbor]], error) {
	saved, err := s.storeNeighbors(ctx, 0, in.Body.Neighbors, true)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, "neighbor.import", "", map[string]any{"count": len(saved)})
	return items(saved), nil
}

func (s *Server) storeNeighbors(ctx context.Context, id int64, ins []NeighborInput, replace bool) ([]metastore.Neighbor, error) {
	ns := make([]metastore.Neighbor, len(ins))
	for i := range ins {
		var err error
		if ns[i], err = s.neighborRecord(id, &ins[i]); err != nil {
			return nil, err
		}
	}
	saved, err := s.meta.SaveNeighbors(ctx, ns, replace)
	if err != nil {
		if errors.Is(err, metastore.ErrConflict) {
			return nil, huma.Error409Conflict("Another entry covers this address on the same collector.")
		}
		return nil, s.failure(ctx, err)
	}
	return saved, nil
}

// LocationInput is the editable part of a location.
type LocationInput struct {
	Name   string   `json:"name" minLength:"1" maxLength:"100"`
	Ranges []string `json:"ranges" maxItems:"1000" doc:"Addresses that the routers there connect from, such as 10.1.0.0/16. The most specific range decides"`
}

type locationBody struct {
	Body LocationInput
}

func (s *Server) saveLocations(ctx context.Context, id int64, ins []LocationInput, replace bool) (*empty, error) {
	ls := make([]metastore.Location, len(ins))
	for i, in := range ins {
		ls[i] = metastore.Location{ID: id, Name: strings.TrimSpace(in.Name), Ranges: []string{}}
		if err := plainName("name", ls[i].Name); err != nil {
			return nil, err
		}
		for _, r := range trimmed(in.Ranges) {
			p, err := collector.Range(r)
			if err != nil {
				return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("%q is neither an IP address nor a range such as 10.1.0.0/16.", r))
			}
			ls[i].Ranges = append(ls[i].Ranges, p)
		}
	}
	err := s.meta.SaveLocations(ctx, ls, replace, func(all []metastore.Location) error {
		places := make([]*pb.Place, len(all))
		for i, l := range all {
			places[i] = &pb.Place{Name: l.Name, Ranges: l.Ranges}
		}
		if err := collector.CheckPlaces(places); err != nil {
			return huma.Error422UnprocessableEntity("Not saved: " + err.Error() + ".")
		}
		return nil
	})
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	for _, l := range ls {
		s.audit(ctx, "location.save", l.Name, map[string]any{"ranges": l.Ranges})
	}
	return &empty{}, nil
}
