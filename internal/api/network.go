package api

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

func (s *Server) registerNetwork(api huma.API) {
	const tag = "Network"
	add(api, auth.Viewer, http.MethodGet, "/peers", "peers", "List peers with their live route counts", tag, s.peers)
	add(api, auth.Operator, http.MethodDelete, "/peers", "remove-peers", "Forget sessions of a router that are down. They come back if the router reports them again", tag, s.removePeers)
	add(api, auth.Viewer, http.MethodGet, "/routers", "routers", "List routers with their sessions added up", tag, s.routers)
	add(api, auth.Viewer, http.MethodGet, "/routers/owners", "address-owners", "Which routers have these addresses, or a neighbor there", tag, func(ctx context.Context, in *struct {
		Addresses []string `query:"address" required:"true" minItems:"1" maxItems:"200" doc:"Separated by commas"`
	}) (*out[list[metastore.AddressOwner]], error) {
		os, err := s.meta.AddressOwners(ctx, in.Addresses)
		return items(os), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPut, "/routers/names", "name-routers", "Give routers a name of your own, whatever they call themselves", tag, s.nameRouters)
	add(api, auth.Viewer, http.MethodGet, "/peers/events", "peer-events", "Session changes, newest first", tag, s.peerEvents)
}

// PeerInfo is a peer with its live route counts.
type PeerInfo struct {
	metastore.Peer
	Routes map[string]uint64 `json:"routes" doc:"Live routes by address family"`
	// HeldUntil belongs to HeldSince.
	HeldUntil *time.Time `json:"held_until,omitempty" doc:"When its last known routes are withdrawn unless it is back"`
	Counted   *Counted   `json:"counted,omitempty" doc:"What the router last counted itself, if it sends statistics over BMP. Only with router"`
}

// Counted is what a router counted itself about one session.
type Counted struct {
	At     time.Time                `json:"at"`
	Counts []routestore.RouterCount `json:"counts"`
}

func (s *Server) peers(ctx context.Context, in *struct {
	Router string `query:"router" maxLength:"200" doc:"Only the sessions of the router with this name. Without it the answer can be very long, see /routers"`
}) (*out[list[PeerInfo]], error) {
	load := s.meta.Peers
	if in.Router != "" {
		load = func(ctx context.Context) ([]metastore.Peer, error) { return s.meta.PeersOf(ctx, in.Router) }
	}
	ps, err := load(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	// The sessions matter most when something is broken, so they are shown
	// without counts rather than not at all.
	var counts []routestore.PeerCount
	if !s.health.routesDown() {
		if counts, err = remember(ctx, &s.cache, "peers", statsTTL, s.routes.PeerCounts); err != nil {
			s.log.Warn("could not count routes", "error", err)
		}
	}
	infos := make([]PeerInfo, len(ps))
	index := map[[2]string]int{}
	for i := range ps {
		infos[i] = PeerInfo{Peer: ps[i], Routes: map[string]uint64{}}
		if since := ps[i].HeldSince; since != nil {
			until := since.Add(s.cfg.HoldRoutes)
			infos[i].HeldUntil = &until
		}
		index[[2]string{ps[i].Collector, ps[i].ID}] = i
	}
	for _, c := range counts {
		if i, ok := index[[2]string{c.Collector, c.PeerID}]; ok {
			infos[i].Routes[c.Family] = c.Routes
		}
	}
	if in.Router != "" && !s.health.routesDown() {
		s.addCounted(ctx, infos, index)
	}
	return items(infos), nil
}

// addCounted adds what the router counted in the sessions that are up now.
func (s *Server) addCounted(ctx context.Context, infos []PeerInfo, index map[[2]string]int) {
	views := make([]routestore.View, 0, len(infos))
	for i := range infos {
		if infos[i].Source == "bmp" && infos[i].Up {
			views = append(views, routestore.View{Collector: infos[i].Collector, PeerID: infos[i].ID})
		}
	}
	counts, err := s.routes.RouterCounts(ctx, views)
	if err != nil {
		s.log.Warn("could not read what a router counted", "error", err)
	}
	for _, c := range counts {
		p := &infos[index[[2]string{c.Collector, c.PeerID}]]
		if c.At.Before(p.Since) {
			continue
		}
		if p.Counted == nil {
			p.Counted = &Counted{At: c.At}
		}
		p.Counted.Counts = append(p.Counted.Counts, c)
	}
}

type removed struct {
	Removed int `json:"removed"`
}

func (s *Server) removePeers(ctx context.Context, in *struct {
	Router    string `query:"router" required:"true" minLength:"1" maxLength:"200" doc:"The name of the router"`
	Collector string `query:"collector" maxLength:"200" doc:"With id, only this session"`
	ID        string `query:"id" maxLength:"200" doc:"With collector, only this session. Without both, all that are down"`
}) (*out[removed], error) {
	if (in.Collector == "") != (in.ID == "") {
		return nil, huma.Error422UnprocessableEntity("Name both the collector and the session, or neither.")
	}
	n, err := s.meta.RemovePeers(ctx, in.Router, in.Collector, in.ID, caller(ctx).Name)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if n == 0 {
		return nil, huma.Error409Conflict("Nothing to remove. The session is up or already gone, or its routes are not withdrawn yet. Try again in a few minutes.")
	}
	s.audit(ctx, "session.remove", in.Router, map[string]any{"collector": in.Collector, "id": in.ID, "sessions": n})
	return &out[removed]{removed{n}}, nil
}

func (s *Server) peerEvents(ctx context.Context, in *struct {
	Since  time.Time `query:"since" doc:"Defaults to 7 days ago"`
	Router string    `query:"router" maxLength:"200" doc:"Only of the router with this name"`
	Q      string    `query:"q" maxLength:"100" doc:"Part of a router, a neighbor, a collector or a reason"`
	Before int64     `query:"before" minimum:"0" doc:"Continue after the event with this ID"`
	Limit  int       `query:"limit" default:"200" minimum:"1" maximum:"1000"`
}) (*out[list[metastore.PeerEvent]], error) {
	if in.Since.IsZero() {
		in.Since = time.Now().Add(-7 * 24 * time.Hour)
	}
	es, err := s.meta.PeerEvents(ctx, in.Since, in.Router, in.Q, in.Before, in.Limit)
	return items(es), s.failure(ctx, err)
}

const statsTTL = 15 * time.Second

// prepared returns a summary. Nobody waits for a look at every route, unless
// there has never been one.
func prepared[T any](ctx context.Context, s *Server, name string, count func(context.Context) (T, error)) (summary.Made[T], error) {
	return remember(ctx, &s.cache, name, statsTTL, func(ctx context.Context) (summary.Made[T], error) {
		return summary.Read(ctx, s.routes, name, count)
	})
}

func (s *Server) registerAnalytics(api huma.API) {
	const tag = "Analytics"
	add(api, auth.Viewer, http.MethodGet, "/overview", "overview", "Totals and health", tag, s.overview)
	add(api, auth.Viewer, http.MethodGet, "/analytics/churn", "churn", "Announcements and withdrawals over time", tag, func(ctx context.Context, in *seriesIn) (*out[list[routestore.ChurnPoint]], error) {
		f, err := s.series(ctx, in)
		if err != nil {
			return nil, err
		}
		ps, err := s.routes.Churn(ctx, f)
		return items(ps), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/analytics/sizes", "table-sizes", "Table size over time by family", tag, func(ctx context.Context, in *seriesIn) (*out[list[routestore.SizePoint]], error) {
		f, err := s.series(ctx, in)
		if err != nil {
			return nil, err
		}
		ps, err := s.routes.Sizes(ctx, f)
		return items(ps), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/analytics/drops", "drops", "What a router rejected or dropped over time, if it sends statistics over BMP", tag, s.drops)
	add(api, auth.Viewer, http.MethodGet, "/analytics/distribution/{by}", "distribution", "Rank destinations by an attribute", tag, s.distribution)
	add(api, auth.Viewer, http.MethodGet, "/analytics/egress", "egress", "Which routers carry each router's traffic out", tag, func(ctx context.Context, in *struct {
		Family string `query:"family" default:"ipv4-unicast" enum:"ipv4-unicast,ipv6-unicast,ipv4-labeled,ipv6-labeled,vpnv4,vpnv6,l2vpn-evpn,l2vpn-vpls"`
	}) (*out[tally[perspective.EgressRow]], error) {
		rows, at, err := s.egress(ctx, in.Family)
		return tallied(rows, at), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/analytics/egress/shares", "egress-shares", "Through which routers the traffic of each location or router leaves, a page at a time", tag, s.egressShares)
	add(api, auth.Viewer, http.MethodGet, "/analytics/flapping", "flapping", "Destinations that change most", tag, s.flapping)

	const at = "Anomalies"
	add(api, auth.Viewer, http.MethodGet, "/anomalies", "anomalies", "List anomalies, newest first", at, s.anomalies)
	add(api, auth.Viewer, http.MethodGet, "/anomalies/kinds", "anomaly-kinds", "What the detectors look for", at, s.anomalyKinds)
	add(api, auth.Operator, http.MethodPut, "/anomalies/kinds/{kind}", "switch-anomaly-kind", "Turn a kind of anomaly on or off, or say whose routes it looks at. Turning it off resolves the open ones", at, s.switchKind)
	add(api, auth.Viewer, http.MethodGet, "/anomalies/scope", "anomaly-scope", "Whose routes the detectors look at", at, s.anomalyScope)
	add(api, auth.Operator, http.MethodPut, "/anomalies/scope", "set-anomaly-scope", "Look at every route, or only at those of your own networks. Narrowing it resolves the open anomalies about others", at, s.setAnomalyScope)
	add(api, auth.Operator, http.MethodPatch, "/anomalies/{id}", "update-anomaly", "Acknowledge, resolve or reopen an anomaly", at, s.updateAnomaly)
}

type overviewOut struct {
	Degraded   []string                 `json:"degraded" enum:"routes" doc:"Databases that do not answer. The rest of the answer leaves out what they hold"`
	CountedAt  *time.Time               `json:"counted_at,omitempty" doc:"When the routes were counted"`
	Families   []routestore.FamilyCount `json:"families"`
	Anomalies  []metastore.AnomalyCount `json:"open_anomalies"`
	PeersUp    int                      `json:"peers_up"`
	PeersDown  int                      `json:"peers_down"`
	Collectors int                      `json:"collectors_online"`
	Offline    int                      `json:"collectors_offline"`
	VRFs       int                      `json:"vrfs"`
	History    routestore.Coverage      `json:"history"`
	ROAs       int                      `json:"roas"`
	ROAsLoaded *time.Time               `json:"roas_loaded_at,omitempty"`
}

func (s *Server) overview(ctx context.Context, _ *empty) (*out[overviewOut], error) {
	o, err := remember(ctx, &s.cache, "overview", overviewTTL, func(ctx context.Context) (o overviewOut, err error) {
		o.Families, o.Degraded = []routestore.FamilyCount{}, []string{}
		if s.health.routesDown() {
			o.Degraded = append(o.Degraded, "routes")
		} else {
			fs, err := prepared(ctx, s, summary.Sizes, func(ctx context.Context) ([]routestore.FamilyCount, error) {
				vs, err := s.standbys(ctx, time.Time{})
				if err != nil {
					return nil, err
				}
				return s.routes.Families(ctx, vs)
			})
			if err != nil {
				return o, err
			}
			o.Families, o.CountedAt = append(o.Families, fs.Value...), &fs.At
		}
		if len(o.Degraded) == 0 {
			if o.History, err = s.routes.Coverage(ctx); err != nil {
				return o, err
			}
		}
		cs, err := s.meta.Collectors(ctx)
		if err != nil {
			return o, err
		}
		for i := range cs {
			if cs[i].Connected {
				o.Collectors++
			} else if !cs[i].Revoked {
				o.Offline++
			}
		}
		o.VRFs, err = s.meta.CountVRFs(ctx, "")
		n, at := s.rpki.Status()
		if o.ROAs = n; n > 0 {
			o.ROAsLoaded = &at
		}
		return o, err
	})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if o.Anomalies, err = remember(ctx, &s.cache, openAnomalies, overviewTTL, s.meta.OpenAnomalies); err != nil {
		return nil, s.failure(ctx, err)
	}
	if o.Anomalies == nil {
		o.Anomalies = []metastore.AnomalyCount{}
	}
	n, err := remember(ctx, &s.cache, sessions, overviewTTL, func(ctx context.Context) (n struct{ up, down int }, err error) {
		ps, err := s.meta.Peers(ctx)
		for i := range ps {
			if ps[i].Up {
				n.up++
			} else {
				n.down++
			}
		}
		return n, err
	})
	o.PeersUp, o.PeersDown = n.up, n.down
	return &out[overviewOut]{o}, s.failure(ctx, err)
}

// Results of the cache that the menu shows. Pages ask for them once when they
// change, so an answer from before the change would stay on the screen.
const (
	openAnomalies = "open anomalies"
	sessions      = "sessions"
	overviewTTL   = 5 * time.Second
)

// changed forgets what a change made wrong.
func (s *Server) changed(topic string) {
	if topic == live.Anomalies || topic == live.Resync {
		s.cache.forget(openAnomalies)
	}
	if topic == live.Network || topic == live.Resync {
		s.cache.forget(sessions)
	}
}

type seriesIn struct {
	RangeInput
	Family    string `query:"family" maxLength:"40"`
	Collector string `query:"collector" maxLength:"100"`
	Peer      string `query:"peer_id" maxLength:"100"`
	Router    string `query:"router" maxLength:"200" doc:"Only the sessions of the router with this name"`
	Points    int    `query:"points" default:"120" minimum:"10" maximum:"500" doc:"Roughly how many points to return"`
}

// viewsOf lists the sessions of a router. It is never nil, which would mean all.
func (s *Server) viewsOf(ctx context.Context, router string, standby bool) ([]routestore.View, error) {
	ps, err := s.meta.PeersOf(ctx, router)
	views := make([]routestore.View, 0, len(ps))
	for i := range ps {
		if standby || !ps[i].Standby() {
			views = append(views, routestore.View{Collector: ps[i].Collector, PeerID: ps[i].ID})
		}
	}
	return views, err
}

func (s *Server) series(ctx context.Context, in *seriesIn) (routestore.SeriesFilter, error) {
	f, err := in.filter()
	if err != nil || in.Router == "" {
		return f, err
	}
	f.Views, err = s.viewsOf(ctx, in.Router, true)
	return f, s.failure(ctx, err)
}

// drops adds up only one copy of each session, or one that several collectors
// see would count twice.
func (s *Server) drops(ctx context.Context, in *struct {
	RangeInput
	Router    string `query:"router" required:"true" minLength:"1" maxLength:"200" doc:"The name of the router"`
	Collector string `query:"collector" maxLength:"100"`
	Peer      string `query:"peer_id" maxLength:"100"`
	Points    int    `query:"points" default:"120" minimum:"10" maximum:"500" doc:"Roughly how many points to return"`
}) (*out[list[routestore.DropPoint]], error) {
	series := seriesIn{RangeInput: in.RangeInput, Collector: in.Collector, Peer: in.Peer, Points: in.Points}
	f, err := series.filter()
	if err != nil {
		return nil, err
	}
	if f.Views, err = s.viewsOf(ctx, in.Router, in.Peer != ""); err != nil {
		return nil, s.failure(ctx, err)
	}
	ps, err := s.routes.Drops(ctx, f)
	return items(ps), s.failure(ctx, err)
}

func (in *seriesIn) filter() (routestore.SeriesFilter, error) {
	from, to, err := in.bounds()
	step := max(to.Sub(from)/time.Duration(max(in.Points, 1)), time.Minute).Truncate(time.Minute)
	return routestore.SeriesFilter{Collector: in.Collector, PeerID: in.Peer, Family: in.Family, From: from, To: to, Step: step}, err
}

func (s *Server) distribution(ctx context.Context, in *struct {
	By     routestore.Distribution `path:"by" enum:"origin_as,transit_as,next_hop,community,route_target,prefix_length,as_path_length,evpn_type,vni,neighbor_as"`
	Family string                  `query:"family" maxLength:"40" enum:"ipv4-unicast,ipv6-unicast,ipv4-labeled,ipv6-labeled,vpnv4,vpnv6,l2vpn-vpls,l2vpn-evpn"`
	Router string                  `query:"router" maxLength:"100" doc:"Count only what this router reports"`
	Limit  int                     `query:"limit" default:"20" minimum:"1" maximum:"200"`
}) (*out[tally[routestore.Bucket]], error) {
	if in.Router != "" { // Not cached: names are free text.
		bs, err := s.routes.Distribution(ctx, in.By, in.Family, in.Router, in.Limit)
		return tallied(bs, time.Now()), s.failure(ctx, err)
	}
	bs, err := prepared(ctx, s, summary.Distribution(in.By, in.Family), func(ctx context.Context) ([]routestore.Bucket, error) {
		return s.routes.Distribution(ctx, in.By, in.Family, "", summary.MostBuckets)
	})
	return tallied(bs.Value[:min(len(bs.Value), in.Limit)], bs.At), s.failure(ctx, err)
}

func (s *Server) flapping(ctx context.Context, in *struct {
	Hours  int    `query:"hours" default:"1" minimum:"1" maximum:"168"`
	Router string `query:"router" maxLength:"200" doc:"Only as this router reports them"`
	Limit  int    `query:"limit" default:"50" minimum:"1" maximum:"500"`
}) (*out[list[routestore.Flapper]], error) {
	var views []routestore.View
	if in.Router != "" {
		var err error
		if views, err = s.viewsOf(ctx, in.Router, true); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	fs, err := s.routes.Flappers(ctx, time.Now().Add(-time.Duration(in.Hours)*time.Hour), 3, nil, views, in.Limit)
	return items(fs), s.failure(ctx, err)
}

func (s *Server) anomalies(ctx context.Context, in *struct {
	Status   string `query:"status" enum:"open,acknowledged,resolved"`
	Severity string `query:"severity" enum:"critical,warning,info"`
	Kind     string `query:"kind" maxLength:"60"`
	NLRI     string `query:"nlri" maxLength:"400"`
	Q        string `query:"q" maxLength:"200" doc:"Part of the title or the route"`
	Before   int64  `query:"before" minimum:"0" doc:"Return anomalies with a lower ID"`
	Limit    int    `query:"limit" default:"100" minimum:"1" maximum:"500"`
}) (*out[list[metastore.Anomaly]], error) {
	as, err := s.meta.Anomalies(ctx, metastore.AnomalyFilter{Status: in.Status, Severity: in.Severity, Kind: in.Kind, NLRI: in.NLRI, Text: in.Q, Before: in.Before, Limit: in.Limit})
	return items(as), s.failure(ctx, err)
}

func (s *Server) updateAnomaly(ctx context.Context, in *struct {
	IDInput
	Body struct {
		Status string `json:"status" enum:"open,acknowledged,resolved"`
		Note   string `json:"note,omitempty" maxLength:"2000"`
	}
}) (*out[metastore.Anomaly], error) {
	a, err := s.meta.UpdateAnomaly(ctx, in.ID, in.Body.Status, in.Body.Note, caller(ctx).Name)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "anomaly."+in.Body.Status, a.Title, nil)
	return &out[metastore.Anomaly]{a}, nil
}

// KindInfo is a kind of anomaly and whether it is looked for.
type KindInfo struct {
	metastore.AnomalyKind
	Scoped bool   `json:"scoped" doc:"Whether it can be limited to your own networks. The others are about your own routers in any case"`
	Needs  string `json:"needs,omitempty" enum:"rpki,aspa,unassigned" doc:"What is missing. Until then, this kind finds nothing"`
}

func (s *Server) anomalyKinds(ctx context.Context, _ *empty) (*out[list[KindInfo]], error) {
	set, err := s.meta.AnomalyKinds(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	kinds := []KindInfo{}
	for _, k := range detect.Kinds() {
		info := KindInfo{AnomalyKind: metastore.AnomalyKind{Kind: k, Enabled: true}}
		if i := slices.IndexFunc(set, func(x metastore.AnomalyKind) bool { return x.Kind == k }); i >= 0 {
			info.AnomalyKind = set[i]
		}
		info.Scoped = slices.Contains(detect.Scoped, k)
		roas, _ := s.rpki.Status()
		switch k {
		case detect.KindRPKIInvalid, detect.KindOwnInvalid, detect.KindOwnUncovered:
			if roas == 0 {
				info.Needs = "rpki"
			}
		case detect.KindPathInvalid:
			if s.rpki.ASPAs() == 0 {
				info.Needs = "aspa"
			}
		case detect.KindUnassigned:
			if s.bogons.Len() == 0 {
				info.Needs = "unassigned"
			}
		}
		kinds = append(kinds, info)
	}
	return items(kinds), nil
}

func (s *Server) switchKind(ctx context.Context, in *struct {
	Kind string `path:"kind" maxLength:"50"`
	Body struct {
		Enabled bool    `json:"enabled"`
		Scope   *string `json:"scope,omitempty" enum:",all,mine" doc:"Whose routes it looks at. Empty means what the scope for all kinds says. Left out, it stays"`
	}
}) (*empty, error) {
	if !slices.Contains(detect.Kinds(), in.Kind) {
		return nil, huma.Error404NotFound("There is no such kind of anomaly.")
	}
	if in.Body.Scope != nil {
		if !slices.Contains(detect.Scoped, in.Kind) {
			return nil, huma.Error422UnprocessableEntity("This kind is about your own routers, so it cannot be limited.")
		}
		if err := s.meta.LimitAnomalyKind(ctx, in.Kind, *in.Body.Scope, caller(ctx).Name); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	if err := s.meta.SetAnomalyKind(ctx, in.Kind, in.Body.Enabled, caller(ctx).Name); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "anomaly-kind.switch", in.Kind, map[string]any{"enabled": in.Body.Enabled, "scope": in.Body.Scope})
	return &empty{}, nil
}

// ScopeInfo is whose routes the detectors look at.
type ScopeInfo struct {
	metastore.AnomalyScope
	Networks []metastore.ASRange `json:"networks" doc:"Your AS numbers: those marked as such, or else those that your routers use"`
}

func (s *Server) anomalyScope(ctx context.Context, _ *empty) (*out[ScopeInfo], error) {
	set, err := s.meta.AnomalyScope(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	own, err := s.meta.OwnNetworks(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if own == nil {
		own = []metastore.ASRange{}
	}
	return &out[ScopeInfo]{ScopeInfo{set, own}}, nil
}

func (s *Server) setAnomalyScope(ctx context.Context, in *struct {
	Body struct {
		Scope    string         `json:"scope" enum:"all,mine"`
		Prefixes []netip.Prefix `json:"prefixes" maxItems:"1000"`
	}
}) (*empty, error) {
	for i, p := range in.Body.Prefixes {
		if in.Body.Prefixes[i] = p.Masked(); p.Bits() == 0 {
			return nil, huma.Error422UnprocessableEntity(p.String() + " holds every address. Choose everything instead.")
		}
	}
	if err := s.meta.SetAnomalyScope(ctx, in.Body.Scope, in.Body.Prefixes, caller(ctx).Name); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "anomaly-scope.set", in.Body.Scope, map[string]any{"prefixes": len(in.Body.Prefixes)})
	return &empty{}, nil
}
