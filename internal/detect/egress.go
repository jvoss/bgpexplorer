package detect

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/perspective"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

const (
	// egressEvery spaces out what reads whole tables.
	egressEvery = 5 * time.Minute
	// moved is the part of a table that has to change its way at once.
	moved = 0.5
	// atLocation is how many routers make a habit.
	atLocation = 3
)

// egressMemory is how every router's table was split at the last look.
type egressMemory struct {
	at     time.Time
	shares map[string]map[string]float64 // By family and router, then egress.
	names  map[string]string             // Of routers, by session.
}

// egresses compares how routers leave the network: with before, with what is
// up, and with the others at the same location.
func (d *Detector) egresses(ctx context.Context, p *pass) error {
	if p.to.Sub(d.egress.at) < egressEvery {
		return nil
	}
	peers := make([]metastore.Peer, 0, len(p.peers))
	up, settling := map[string]bool{}, map[string]bool{}
	for k := range p.peers {
		x := p.peers[k]
		peers = append(peers, x)
		up[x.RouterName] = up[x.RouterName] || x.Up
		settling[x.RouterName] = settling[x.RouterName] || p.settling(x.Collector, x.ID)
	}
	// Under another name a router would look like another way out. Comparing
	// starts anew then, at the next look.
	names := make(map[string]string, len(peers))
	for i := range peers {
		k := peers[i].Collector + "/" + peers[i].ID
		names[k] = peers[i].RouterName
		if old, ok := d.egress.names[k]; ok && old != names[k] {
			d.egress.shares = nil
		}
	}
	now := map[string]map[string]float64{}
	for _, family := range []string{"ipv4-unicast", "ipv6-unicast"} {
		uses, err := d.routes.HopUses(routestore.Background(ctx), family)
		if err != nil {
			return err
		}
		rows := perspective.Egress(uses, peers)
		for i := range rows {
			if r := &rows[i]; r.Destinations >= d.cfg.MinRoutes {
				now[family+" "+r.Router] = shares(r)
			}
		}
		d.shifts(p, family, rows, now, settling)
		downs(p, family, rows, up)
		d.outliers(p, family, rows)
	}
	d.egress = egressMemory{p.to, now, names}
	return nil
}

func shares(r *perspective.EgressRow) map[string]float64 {
	s := map[string]float64{}
	for _, u := range r.Uses {
		s[u.Egress] = float64(u.Destinations) / float64(r.Destinations)
	}
	return s
}

func (d *Detector) shifts(p *pass, family string, rows []perspective.EgressRow, now map[string]map[string]float64, settling map[string]bool) {
	type move struct{ from, to string }
	routers := map[move]map[string]bool{}
	for i := range rows {
		name := rows[i].Router
		before, after := d.egress.shares[family+" "+name], now[family+" "+name]
		if before == nil || after == nil || settling[name] {
			continue
		}
		var m move
		lost, won := 0.0, 0.0
		for e, s := range before {
			if x := s - after[e]; x > lost {
				m.from, lost = e, x
			}
		}
		for e, s := range after {
			if x := s - before[e]; x > won {
				m.to, won = e, x
			}
		}
		if lost < moved || won == 0 {
			continue
		}
		if routers[m] == nil {
			routers[m] = map[string]bool{}
		}
		routers[m][name] = true
	}
	for m, rs := range routers {
		p.add(metastore.Anomaly{Kind: KindEgressShift, Severity: Warning, Family: family,
			Title: fmt.Sprintf("%s moved most routes from %s to %s", who(rs), m.from, m.to)},
			map[string]any{"from": m.from, "to": m.to, "routers": some(rs), "router_count": len(rs)}, family, m.from, m.to)
	}
}

// downs finds next hops that nobody answers for any more. Routers that keep
// using them drop traffic, unless only the session with the collector is gone.
func downs(p *pass, family string, rows []perspective.EgressRow, up map[string]bool) {
	users, most := map[string]map[string]bool{}, map[string]uint64{}
	for i := range rows {
		r := &rows[i]
		for _, u := range r.Uses {
			if !u.Known || up[u.Egress] || !up[r.Router] || u.Egress == r.Router {
				continue
			}
			if users[u.Egress] == nil {
				users[u.Egress] = map[string]bool{}
			}
			users[u.Egress][r.Router] = true
			most[u.Egress] = max(most[u.Egress], u.Destinations)
		}
	}
	for egress, rs := range users {
		verb := "send"
		if len(rs) == 1 {
			verb = "sends"
		}
		p.add(metastore.Anomaly{Kind: KindEgressDown, Severity: Critical, Family: family,
			Title: fmt.Sprintf("%s still %s traffic to %s, whose sessions are down", who(rs), verb, egress)},
			map[string]any{"egress": egress, "destinations": most[egress], "routers": some(rs), "router_count": len(rs)}, family, egress)
	}
}

// outliers finds routers whose main egress differs from that of the others at
// their location, which is what a forgotten metric looks like. Routers without
// a location have nobody to be compared with.
// outliers is off unless somebody turns it on. It compares places, not routers: several edge routers and upstreams at
// one site share the traffic on purpose.
func (d *Detector) outliers(p *pass, family string, rows []perspective.EgressRow) {
	where := map[string]string{}
	for i := range rows {
		where[rows[i].Router] = rows[i].Location
	}
	type habit struct{ router, at string }
	places := map[string][]habit{}
	for i := range rows {
		r := &rows[i]
		if r.Location == "" || r.Destinations < d.cfg.MinRoutes {
			continue
		}
		// Most of the table has to leave at one place to call it a habit.
		shares, border := map[string]uint64{}, false
		for _, u := range r.Uses {
			border = border || u.Egress == r.Router
			if at := where[u.Egress]; at != "" {
				shares[at] += u.Destinations
			}
		}
		for at, n := range shares {
			// A border router uses its own upstreams. That is its purpose.
			if !border && n*2 > r.Destinations {
				places[r.Location] = append(places[r.Location], habit{r.Router, at})
			}
		}
	}
	for place, hs := range places {
		if len(hs) < atLocation {
			continue
		}
		n := map[string]int{}
		for _, h := range hs {
			n[h.at]++
		}
		for _, h := range hs {
			for usual, k := range n {
				if usual == h.at || k*5 < len(hs)*4 {
					continue
				}
				p.add(metastore.Anomaly{Kind: KindOutlier, Severity: Info, Family: family,
					Title: fmt.Sprintf("%s sends most traffic out at %s, while others at %s use %s", h.router, h.at, place, usual)},
					map[string]any{"router": h.router, "location": place, "leaves_at": h.at, "usual": usual, "others": k}, family, h.router)
			}
		}
	}
}

// who names a few routers or counts many.
func who(rs map[string]bool) string {
	if len(rs) > 2 {
		return fmt.Sprintf("%d routers", len(rs))
	}
	return strings.Join(some(rs), " and ")
}
