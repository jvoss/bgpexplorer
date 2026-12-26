package api

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

// RouterInfo is a router with the routes of its sessions.
type RouterInfo struct {
	metastore.Router
	Routes uint64 `json:"routes" doc:"Live routes in all its views. What several collectors see counts once"`
}

type routersIn struct {
	Q        string `query:"q" maxLength:"100" doc:"Part of a name, a location or an address"`
	Problems bool   `query:"problems" doc:"Only routers with a session that is down"`
	Sort     string `query:"sort" default:"down" enum:"name,location,address,down,sessions,routes,resets,changed"`
	Desc     bool   `query:"desc" doc:"Largest first. Without sort, routers with a problem always come first"`
	Offset   int    `query:"offset" minimum:"0" maximum:"200000"`
	Limit    int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

type routerPage struct {
	Items    []RouterInfo `json:"items"`
	Total    int          `json:"total" doc:"Matches in all"`
	Routers  int          `json:"routers" doc:"Routers in all"`
	Up       int          `json:"up" doc:"Routers with at least one session that is up"`
	Sessions int          `json:"sessions" doc:"Sessions of all routers"`
}

func (s *Server) routers(ctx context.Context, in *routersIn) (*out[routerPage], error) {
	all, err := s.meta.Routers(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	// As with /peers, the sessions matter more than the counts.
	var routes map[string]uint64
	if !s.health.routesDown() {
		if routes, err = remember(ctx, &s.cache, "routers", statsTTL, s.routesOfRouters); err != nil {
			s.log.Warn("could not count routes", "error", err)
		}
	}
	page := routerPage{Items: []RouterInfo{}, Routers: len(all)}
	text := strings.ToLower(strings.TrimSpace(in.Q))
	var found []RouterInfo
	for i := range all {
		r := RouterInfo{all[i], routes[all[i].Name]}
		page.Sessions += r.Sessions
		if r.Down < r.Sessions {
			page.Up++
		}
		if in.Problems && r.Down == 0 {
			continue
		}
		if strings.Contains(strings.ToLower(r.Name+"\n"+r.Location+"\n"+r.Address), text) {
			found = append(found, r)
		}
	}
	slices.SortFunc(found, func(a, b RouterInfo) int {
		c := routerOrder(in.Sort, &a, &b)
		if in.Desc {
			c = -c
		}
		return cmp.Or(c, natural(a.Name, b.Name))
	})
	page.Total = len(found)
	page.Items = append(page.Items, slicePage(found, in.Offset, in.Limit)...)
	return &out[routerPage]{page}, nil
}

func routerOrder(by string, a, b *RouterInfo) int {
	switch by {
	case "location":
		return natural(a.Location, b.Location)
	case "address":
		return natural(a.Address, b.Address)
	case "sessions":
		return cmp.Compare(a.Sessions, b.Sessions)
	case "routes":
		return cmp.Compare(a.Routes, b.Routes)
	case "resets":
		return cmp.Compare(a.Resets, b.Resets)
	case "changed":
		return a.Changed.Compare(b.Changed)
	case "down":
		return cmp.Compare(min(b.Down, 1), min(a.Down, 1))
	default:
		return natural(a.Name, b.Name)
	}
}

func (s *Server) routesOfRouters(ctx context.Context) (map[string]uint64, error) {
	counts, err := s.routes.PeerCounts(ctx)
	if err != nil {
		return nil, err
	}
	speakers, err := s.meta.Speakers(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[metastore.Copy]string, len(speakers))
	for i := range speakers {
		names[speakers[i].Copy] = speakers[i].Router
	}
	out := map[string]uint64{}
	for i := range counts {
		if name, ok := names[metastore.Copy{Collector: counts[i].Collector, PeerID: counts[i].PeerID}]; ok {
			out[name] += counts[i].Routes
		}
	}
	return out, nil
}

func slicePage[T any](all []T, offset, limit int) []T {
	offset = min(offset, len(all))
	return all[offset:min(offset+limit, len(all))]
}

// natural compares names as people do: r9 comes before r10.
func natural(a, b string) int {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	number := func(s string) (string, string) {
		n := 0
		for n < len(s) && digit(s[n]) {
			n++
		}
		return strings.TrimLeft(s[:n], "0"), s[n:]
	}
	a, b = strings.ToLower(a), strings.ToLower(b)
	for a != "" && b != "" {
		if digit(a[0]) && digit(b[0]) {
			var x, y string
			x, a = number(a)
			y, b = number(b)
			if c := cmp.Or(cmp.Compare(len(x), len(y)), cmp.Compare(x, y)); c != 0 {
				return c
			}
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func (s *Server) egress(ctx context.Context, family string) ([]perspective.EgressRow, time.Time, error) {
	made, err := remember(ctx, &s.cache, "egress "+family, statsTTL, func(ctx context.Context) (m summary.Made[[]perspective.EgressRow], err error) {
		uses, err := summary.Read(ctx, s.routes, summary.Hops(family), func(ctx context.Context) ([]routestore.HopUse, error) { return s.routes.HopUses(ctx, family) })
		if err != nil {
			return m, err
		}
		peers, err := s.meta.Peers(ctx)
		// A router may have got another name since then.
		names := make(map[string]string, len(peers))
		for i := range peers {
			names[peers[i].Router] = peers[i].RouterName
		}
		for i := range uses.Value {
			u := &uses.Value[i]
			u.RouterName = cmp.Or(names[u.Router], u.RouterName)
		}
		m.Value, m.At = perspective.Egress(uses.Value, peers), uses.At
		return m, err
	})
	return made.Value, made.At, err
}

type sharesOut struct {
	perspective.Shares
	At time.Time `json:"counted_at" doc:"When this was counted"`
}

type sharesIn struct {
	Family string `query:"family" default:"ipv4-unicast" enum:"ipv4-unicast,ipv6-unicast,ipv4-labeled,ipv6-labeled,vpnv4,vpnv6,l2vpn-evpn,l2vpn-vpls"`
	By     string `query:"by" default:"location" enum:"location,router"`
	Exits  int    `query:"exits" default:"10" minimum:"1" maximum:"50" doc:"How many exits to tell apart. The rest are added up"`
	Q      string `query:"q" maxLength:"100" doc:"Part of the location or router"`
	Sort   string `query:"sort" default:"name" maxLength:"200" doc:"name, routers, or one of exits, whose share then counts"`
	Desc   bool   `query:"desc"`
	Offset int    `query:"offset" minimum:"0" maximum:"200000"`
	Limit  int    `query:"limit" default:"100" minimum:"1" maximum:"1000"`
}

func (s *Server) egressShares(ctx context.Context, in *sharesIn) (*out[sharesOut], error) {
	rows, at, err := s.egress(ctx, in.Family)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	res := perspective.Share(rows, in.By == "router", in.Exits)
	text := strings.ToLower(strings.TrimSpace(in.Q))
	res.Items = slices.DeleteFunc(res.Items, func(x perspective.EgressShare) bool {
		return !strings.Contains(strings.ToLower(x.Name), text)
	})
	exit := slices.Index(res.Exits, in.Sort)
	slices.SortFunc(res.Items, func(a, b perspective.EgressShare) int {
		var c int
		switch {
		case in.Sort == "routers":
			c = cmp.Compare(a.Routers, b.Routers)
		case exit >= 0:
			c = cmp.Compare(a.Share(exit), b.Share(exit))
		case (a.Name == "") != (b.Name == ""): // Those without a location come last, in either order.
			return cmp.Compare(b.Name, a.Name)
		default:
			c = natural(a.Name, b.Name)
		}
		if in.Desc {
			c = -c
		}
		return cmp.Or(c, natural(a.Name, b.Name))
	})
	res.Total = len(res.Items)
	res.Items = slicePage(res.Items, in.Offset, in.Limit)
	return &out[sharesOut]{sharesOut{res, at}}, nil
}

type routerNamesIn struct {
	Body struct {
		Names []metastore.RouterName `json:"names" minItems:"1" maxItems:"1000"`
	}
}

func (s *Server) nameRouters(ctx context.Context, in *routerNamesIn) (*empty, error) {
	ns, seen := in.Body.Names, map[string]bool{}
	for i := range ns {
		a, err := netip.ParseAddr(ns[i].Router)
		if err != nil || a.Zone() != "" {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("%q is not an IP address.", ns[i].Router))
		}
		n := &ns[i]
		n.Router, n.Name = a.Unmap().String(), strings.TrimSpace(n.Name)
		if err := plainName("name", n.Name); err != nil {
			return nil, err
		}
		// Invisible characters could make one router look like another.
		if strings.ContainsFunc(n.Name, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return nil, huma.Error422UnprocessableEntity("A name cannot contain control or invisible characters.")
		}
		if seen[n.Router] {
			return nil, huma.Error422UnprocessableEntity(n.Router + " is there twice.")
		}
		seen[n.Router] = true
	}
	if err := s.meta.NameRouters(ctx, ns); err != nil {
		return nil, s.failure(ctx, err)
	}
	for _, n := range ns {
		s.audit(ctx, "router.name", n.Router, map[string]any{"name": n.Name})
	}
	return &empty{}, nil
}
