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
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/sources"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

const (
	maxCandidates = 500
)

// OwnPrefix is a prefix that your networks announce, and how well protected it is.
type OwnPrefix struct {
	Family  string     `json:"family"`
	Prefix  string     `json:"prefix"`
	Origins []uint32   `json:"origins"`
	Routers uint64     `json:"routers" doc:"Routers that announce it"`
	State   rpki.State `json:"state" enum:"valid,invalid,not-found,unknown" doc:"The worst state of its origins"`
	Loose   string     `json:"loose,omitempty" doc:"The ROA that also allows more specific prefixes, which somebody could announce in your name (RFC 9319)"`
	ROAs    []ROA      `json:"roas"`
	Since   time.Time  `json:"since"`
}

type ownPrefixes struct {
	Items    []OwnPrefix         `json:"items"`
	At       time.Time           `json:"counted_at" doc:"When the prefixes were counted"`
	Total    int                 `json:"total"`
	Valid    int                 `json:"valid"`
	Invalid  int                 `json:"invalid"`
	NotFound int                 `json:"not_found"`
	Unknown  int                 `json:"unknown"`
	Loose    int                 `json:"loose"`
	Networks []metastore.ASRange `json:"networks" doc:"What counts as yours: AS numbers marked as your own, or else those that the peered routers use"`
}

func (s *Server) registerInsights(api huma.API) {
	const tag = "Insights"
	add(api, auth.Viewer, http.MethodGet, "/insights/own-prefixes", "own-prefixes", "The prefixes that your networks announce, and whether RPKI protects them", tag, s.ownPrefixes)
	add(api, auth.Viewer, http.MethodGet, "/insights/neighbors", "neighbor-networks", "What each neighboring network brings, and what only it can reach", tag, func(ctx context.Context, in *struct {
		Family string `query:"family" default:"ipv4-unicast" enum:"ipv4-unicast,ipv6-unicast"`
	}) (*out[tally[routestore.NeighborUse]], error) {
		own, err := detect.OwnNetworks(ctx, s.meta)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		us, err := prepared(ctx, s, summary.Neighbors(in.Family, own), func(ctx context.Context) ([]routestore.NeighborUse, error) {
			return s.routes.NeighborUses(ctx, in.Family, own)
		})
		return tallied(us.Value, us.At), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/insights/what-if", "what-if", "What would happen if a router or a network went away", tag, s.whatIf)
	add(api, auth.Viewer, http.MethodGet, "/insights/peering-candidates", "peering-candidates", "Networks behind your transit that share an exchange with you, from PeeringDB", tag, s.candidates)
}

func (s *Server) ownPrefixes(ctx context.Context, in *struct {
	Q     string `query:"q" maxLength:"64" doc:"A prefix, whose more specific ones are included, or an AS number"`
	Show  string `query:"show" enum:"valid,invalid,not-found,unknown,loose"`
	Skip  int    `query:"skip" minimum:"0" maximum:"200000"`
	Limit int    `query:"limit" default:"50" minimum:"1" maximum:"500"`
}) (*out[ownPrefixes], error) {
	nets, err := s.meta.OwnNetworks(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	own, err := detect.OwnNetworks(ctx, s.meta)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	name := summary.Own(own)
	// RPKI is asked now, whenever the prefixes were counted.
	all, err := remember(ctx, &s.cache, "protection of "+name, statsTTL, func(ctx context.Context) (m summary.Made[[]OwnPrefix], err error) {
		ps, err := summary.Read(ctx, s.routes, name, func(ctx context.Context) ([]routestore.OwnPrefix, error) {
			return s.routes.OwnPrefixes(ctx, own, summary.MostPrefixes)
		})
		m.Value, m.At = make([]OwnPrefix, len(ps.Value)), ps.At
		for i := range ps.Value {
			m.Value[i] = s.protection(&ps.Value[i])
		}
		return m, err
	})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	o := ownPrefixes{Items: []OwnPrefix{}, Networks: nets, At: all.At}
	match, err := ownFilter(in.Q)
	if err != nil {
		return nil, err
	}
	for i := range all.Value {
		p := &all.Value[i]
		if !match(p) {
			continue
		}
		switch p.State {
		case rpki.Valid:
			o.Valid++
		case rpki.Invalid:
			o.Invalid++
		case rpki.NotFound:
			o.NotFound++
		default:
			o.Unknown++
		}
		if p.Loose != "" {
			o.Loose++
		}
		if in.Show != "" && in.Show != string(p.State) && (in.Show != "loose" || p.Loose == "") {
			continue
		}
		if o.Total++; o.Total > in.Skip && len(o.Items) < in.Limit {
			o.Items = append(o.Items, *p)
		}
	}
	return &out[ownPrefixes]{o}, nil
}

func ownFilter(q string) (func(*OwnPrefix) bool, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return func(*OwnPrefix) bool { return true }, nil
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(strings.ToUpper(q), "AS"), 10, 32); err == nil {
		return func(p *OwnPrefix) bool { return slices.Contains(p.Origins, uint32(n)) }, nil //nolint:gosec // parsed as 32 bits
	}
	within, err := netip.ParsePrefix(q)
	if a, aerr := netip.ParseAddr(q); aerr == nil {
		return func(p *OwnPrefix) bool { x, _ := netip.ParsePrefix(p.Prefix); return x.Contains(a) }, nil
	}
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("Search for a prefix, an address or an AS number.")
	}
	return func(p *OwnPrefix) bool {
		x, _ := netip.ParsePrefix(p.Prefix)
		return x.Bits() >= within.Bits() && within.Contains(x.Addr())
	}, nil
}

var worse = []rpki.State{rpki.Valid, rpki.Unknown, rpki.NotFound, rpki.Invalid}

func (s *Server) protection(p *routestore.OwnPrefix) OwnPrefix {
	x := p.Prefix()
	o := OwnPrefix{Family: p.Family, Prefix: x.String(), Origins: p.Origins, Routers: p.Routers, State: rpki.Valid, ROAs: []ROA{}, Since: p.Since}
	for i, origin := range p.Origins {
		st, roas := s.rpki.Validate(x, origin)
		if slices.Index(worse, st) > slices.Index(worse, o.State) {
			o.State = st
		}
		for _, r := range roas {
			if i == 0 {
				o.ROAs = append(o.ROAs, ROA{r.ASN, r.Prefix.String(), r.MaxLength, r.TA})
			}
			if r.ASN == origin && r.MaxLength > max(r.Prefix.Bits(), x.Bits()) {
				o.Loose = r.Prefix.String() + " up to /" + strconv.Itoa(r.MaxLength)
			}
		}
	}
	return o
}

type whatIfOut struct {
	Outcomes     []routestore.Outcome     `json:"outcomes" doc:"For each table"`
	Alternatives []routestore.Alternative `json:"alternatives" doc:"Where traffic would go instead, most used first"`
	Hidden       bool                     `json:"hidden" doc:"Some routers send only their best path, so there can be alternatives that nobody can see from here"`
}

func (s *Server) whatIf(ctx context.Context, in *struct {
	Router string   `query:"router" maxLength:"100" doc:"The name of a router that goes away"`
	ASN    uint32   `query:"asn" doc:"A network that goes away, anywhere on the path"`
	Family []string `query:"family" maxItems:"8" enum:"ipv4-unicast,ipv6-unicast,ipv4-labeled,ipv6-labeled,vpnv4,vpnv6,l2vpn-evpn,l2vpn-vpls"`
}) (*out[whatIfOut], error) {
	if (in.Router == "") == (in.ASN == 0) {
		return nil, huma.Error422UnprocessableEntity("Name either a router or an AS number.")
	}
	peers, err := s.meta.Peers(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	loss := routestore.Loss{Router: in.Router, ASN: in.ASN}
	o := whatIfOut{Alternatives: []routestore.Alternative{}, Hidden: slices.ContainsFunc(peers, func(p metastore.Peer) bool { return p.Source == "bgp" })}
	if in.Router != "" {
		if loss.Hops = perspective.Hops(in.Router, peers); len(loss.Hops) == 0 {
			return nil, huma.Error404NotFound("There is no router with this name.")
		}
	}
	os, as, err := s.routes.WhatIf(ctx, &loss, in.Family)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if o.Outcomes = os; os == nil {
		o.Outcomes = []routestore.Outcome{}
	}
	if in.Router == "" {
		o.Alternatives = append(o.Alternatives, as...)
		return &out[whatIfOut]{o}, nil
	}
	// Several next hops can lead to one router.
	owners, at := perspective.Owners(peers), map[[2]string]int{}
	for _, a := range as {
		hop := strings.TrimPrefix(a.To, "::ffff:")
		a.To = cmp.Or(owners[hop], hop)
		k := [2]string{a.Family, a.To}
		if i, ok := at[k]; ok {
			o.Alternatives[i].Destinations += a.Destinations
			continue
		}
		at[k] = len(o.Alternatives)
		o.Alternatives = append(o.Alternatives, a)
	}
	slices.SortStableFunc(o.Alternatives, func(a, b routestore.Alternative) int { return cmp.Compare(b.Destinations, a.Destinations) })
	return &out[whatIfOut]{o}, nil
}

// PeeringCandidate is a network that could become a peer.
type PeeringCandidate struct {
	ASN          uint32   `json:"asn"`
	Destinations uint64   `json:"destinations" doc:"Destinations on paths through it, its own included. A peer usually sends its own and those of its customers"`
	Originated   uint64   `json:"originated" doc:"Destinations that it announces itself"`
	Policy       string   `json:"policy,omitempty" doc:"What it says about peering"`
	Exchanges    []string `json:"exchanges" doc:"Exchanges where you both are"`
}

type candidatesOut struct {
	ASN       uint32             `json:"asn" doc:"The AS number that was looked up"`
	State     string             `json:"state" enum:"ok,off,private,unknown,failed" doc:"off: PeeringDB is not turned on. private: the AS number is not public. unknown: it has no exchange in PeeringDB"`
	Exchanges int                `json:"exchanges" doc:"Exchanges where this AS is present"`
	Items     []PeeringCandidate `json:"items"`
}

func (s *Server) candidates(ctx context.Context, in *struct {
	ASN uint32 `query:"asn" doc:"Your AS number at the exchanges. Left out, the first one of your own is used"`
}) (*out[candidatesOut], error) {
	own, err := detect.OwnNetworks(ctx, s.meta)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	o := candidatesOut{ASN: in.ASN, State: "ok", Items: []PeeringCandidate{}}
	if o.ASN == 0 && len(own) > 0 {
		o.ASN = own[0].First
	}
	made, err := prepared(ctx, s, summary.Beyond(own), func(ctx context.Context) ([]routestore.Reached, error) {
		return s.routes.Beyond(ctx, own, summary.MostReached)
	})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	far := made.Value
	wanted := make([]uint32, len(far))
	for i := range far {
		wanted[i] = far[i].ASN
	}
	m, err := s.out.Meet(ctx, o.ASN, wanted)
	switch {
	case errors.Is(err, sources.ErrOff):
		o.State = "off"
	case errors.Is(err, sources.ErrRefused):
		o.State = "private"
	case errors.Is(err, sources.ErrUnknown):
		o.State = "unknown"
	case err != nil:
		s.log.Warn("could not ask PeeringDB", "error", err)
		o.State = "failed"
	}
	if o.State != "ok" {
		return &out[candidatesOut]{o}, nil
	}
	o.Exchanges = len(m.Exchanges)
	for _, f := range far {
		if m.Members[f.ASN] == nil || f.ASN == o.ASN || len(o.Items) == maxCandidates {
			continue
		}
		c := PeeringCandidate{ASN: f.ASN, Destinations: f.Destinations, Originated: f.Originated, Policy: m.Policies[f.ASN], Exchanges: []string{}}
		for _, ix := range m.Members[f.ASN] {
			c.Exchanges = append(c.Exchanges, m.Exchanges[ix])
		}
		o.Items = append(o.Items, c)
	}
	return &out[candidatesOut]{o}, nil
}
