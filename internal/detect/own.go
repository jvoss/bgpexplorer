package detect

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
)

const (
	ownEvery = 5 * time.Minute
	ownLimit = 200_000
	pathCap  = 200_000
)

// ownMemory is which prefixes a ROA has protected since the start.
type ownMemory struct {
	at        time.Time
	protected map[netip.Prefix]bool
}

// OwnNetworks returns the AS numbers of the operator as ranges.
func OwnNetworks(ctx context.Context, m *metastore.Store) ([]routestore.ASNs, error) {
	rs, err := m.OwnNetworks(ctx)
	out := make([]routestore.ASNs, len(rs))
	for i, r := range rs {
		out[i] = routestore.ASNs{First: uint32(r.First), Last: uint32(r.Last)} //nolint:gosec // came in as uint32
	}
	return out, err
}

// ownPrefixes looks after what the operator announces. An invalid prefix is
// dropped by many networks, so that is an outage in progress.
func (d *Detector) ownPrefixes(ctx context.Context, p *pass) error {
	if n, _ := d.rpki.Status(); n == 0 {
		return errNoData
	}
	if p.to.Sub(d.own.at) < ownEvery {
		return nil
	}
	own, err := OwnNetworks(ctx, d.meta)
	if err != nil {
		return err
	}
	ps, err := d.routes.OwnPrefixes(routestore.Background(ctx), own, ownLimit)
	if err != nil {
		return err
	}
	if d.own.protected == nil {
		d.own.protected = map[netip.Prefix]bool{}
	}
	inside, err := d.insideOnly(ctx, ps, own)
	if err != nil {
		return err
	}
	d.own.at = p.to
	if len(inside) > 0 {
		p.add(metastore.Anomaly{Kind: KindOwnInvalid, Severity: Info,
			Title: plural(len(inside), "more specific prefix", "more specific prefixes") + " of yours would be RPKI invalid outside your network"},
			map[string]any{"prefixes": len(inside), "examples": some(inside)}, "inside")
	}
	for i := range ps {
		x := ps[i].Prefix()
		for _, origin := range ps[i].Origins {
			switch st, _ := d.rpki.Validate(x, origin); {
			case st == rpki.Valid:
				d.own.protected[x] = true
			case st == rpki.Invalid && inside[x.String()]:
			case st == rpki.Invalid:
				p.add(metastore.Anomaly{Kind: KindOwnInvalid, Severity: Critical, Family: ps[i].Family, NLRI: x.String(),
					Title: fmt.Sprintf("Your prefix %s from AS%d is RPKI invalid, so others may drop it", x, origin)},
					map[string]any{"origin": origin, "routers": ps[i].Routers}, x.String(), asn(origin))
			case d.own.protected[x]:
				p.add(metastore.Anomaly{Kind: KindOwnUncovered, Severity: Warning, Family: ps[i].Family, NLRI: x.String(),
					Title: fmt.Sprintf("Your prefix %s has lost its ROA", x)}, map[string]any{"origin": origin}, x.String())
			}
		}
	}
	return nil
}

// insideOnly finds invalid prefixes that nobody has seen leave the network and
// that lie in a valid one. Networks are full of those, and outsiders use the
// larger one.
func (d *Detector) insideOnly(ctx context.Context, ps []routestore.OwnPrefix, own []routestore.ASNs) (map[string]bool, error) {
	valid := map[netip.Prefix]bool{}
	var doubtful []netip.Prefix
	for i := range ps {
		x := ps[i].Prefix()
		for _, origin := range ps[i].Origins {
			switch st, _ := d.rpki.Validate(x, origin); st {
			case rpki.Valid:
				valid[x] = true
			case rpki.Invalid:
				doubtful = append(doubtful, x)
			default:
			}
		}
	}
	doubtful = slices.DeleteFunc(doubtful, func(x netip.Prefix) bool {
		for n := x.Bits() - 1; n > 0; n-- {
			if valid[netip.PrefixFrom(x.Addr(), n).Masked()] {
				return false
			}
		}
		return true
	})
	exported, err := d.routes.Exported(ctx, doubtful, own)
	inside := map[string]bool{}
	for _, x := range doubtful {
		if !exported[x] {
			inside[x.String()] = true
		}
	}
	return inside, err
}

// paths checks new AS paths against what networks publish about their providers.
func (d *Detector) paths(ctx context.Context, p *pass) error {
	if d.rpki.ASPAs() == 0 {
		return nil
	}
	ps, err := d.routes.NewPaths(ctx, p.from, p.to, pathCap)
	if err != nil {
		return err
	}
	type finding struct {
		first    *routestore.PathUse
		leakers  []uint32
		count    uint64
		examples map[string]bool
	}
	found := map[string]*finding{}
	for i := range ps {
		st, leakers := d.rpki.Path(ps[i].ASNs)
		if st != rpki.Invalid {
			continue
		}
		key := make([]string, len(leakers))
		for k, n := range leakers {
			key[k] = "AS" + asn(n)
		}
		leaker := strings.Join(key, " or ")
		f := found[leaker]
		if f == nil {
			f = &finding{first: &ps[i], leakers: leakers, examples: map[string]bool{}}
			found[leaker] = f
		}
		f.count += ps[i].Count
		for _, e := range ps[i].Examples {
			f.examples[e] = true
		}
	}
	for leaker, f := range found {
		p.add(metastore.Anomaly{Kind: KindPathInvalid, Severity: Warning, Collector: f.first.Collector, PeerID: f.first.PeerID,
			Title: leaker + " passes on routes that the networks before it did not give it to pass on"},
			map[string]any{"leakers": f.leakers, "count": f.count, "examples": some(f.examples), "as_path": fmt.Sprint(f.first.ASNs)}, leaker)
	}
	return nil
}

// unassigned finds routes to address space that no registry has given out.
func (d *Detector) unassigned(ctx context.Context, p *pass) error {
	if d.bogons.Len() == 0 {
		return nil
	}
	pairs, err := d.routes.OriginPairs(ctx, p.from, p.to, 500000)
	if err != nil {
		return err
	}
	type finding struct {
		first             *routestore.OriginPair
		prefixes, routers map[string]bool
	}
	found := map[uint32]*finding{}
	for i := range pairs {
		x := &pairs[i]
		pfx := netip.PrefixFrom(x.Addr.Unmap(), int(x.Len))
		if _, bad := d.bogons.Covering(pfx); !bad || p.repeated(x.Collector, x.PeerID) {
			continue
		}
		f := found[x.Origin]
		if f == nil {
			f = &finding{x, map[string]bool{}, map[string]bool{}}
			found[x.Origin] = f
		}
		f.prefixes[pfx.String()], f.routers[p.peerName(x.Collector, x.PeerID)] = true, true
	}
	for origin, f := range found {
		p.add(metastore.Anomaly{Kind: KindUnassigned, Severity: Warning, Collector: f.first.Collector, PeerID: f.first.PeerID,
			Title: fmt.Sprintf("AS%d announces %s in address space that nobody was given", origin, plural(len(f.prefixes), "prefix", "prefixes"))},
			map[string]any{"origin": origin, "prefixes": len(f.prefixes), "examples": some(f.prefixes), "routers": some(f.routers)}, asn(origin))
	}
	return nil
}
