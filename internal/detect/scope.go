package detect

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/sources"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

// Scoped are the kinds that are about routes of anybody. The others are about
// the operator's own routers, whatever these carry.
var Scoped = []string{KindOriginChange, KindSubPrefix, KindRPKIInvalid, KindRouteLeak, KindPathInvalid, KindUnassigned, KindFlapping, KindNoise}

// mostMine bounds the prefixes that a search is narrowed to.
const mostMine = 20_000

var errTooMany = errors.New("your networks announce too many separate prefixes to look only at those")

// narrow reads what each kind looks at, and returns when that was last changed.
func (d *Detector) narrow(ctx context.Context, p *pass, kinds []metastore.AnomalyKind) (time.Time, error) {
	set, err := d.meta.AnomalyScope(ctx)
	if err != nil {
		return time.Time{}, err
	}
	var changed time.Time
	if set.UpdatedAt != nil {
		changed = *set.UpdatedAt
	}
	of := map[string]string{}
	for _, k := range kinds {
		of[k.Kind] = k.Scope
		if k.UpdatedAt != nil {
			changed = later(changed, *k.UpdatedAt)
		}
	}
	for _, k := range Scoped {
		if s := of[k]; s == metastore.ScopeMine || s == "" && set.Scope == metastore.ScopeMine {
			p.narrowed = append(p.narrowed, k)
		}
	}
	if len(p.narrowed) == 0 {
		return changed, nil
	}
	own, err := OwnNetworks(ctx, d.meta)
	if err != nil {
		return changed, err
	}
	ctx = routestore.Background(ctx)
	made, err := summary.Read(ctx, d.routes, summary.Own(own), func(ctx context.Context) ([]routestore.OwnPrefix, error) {
		return d.routes.OwnPrefixes(ctx, own, summary.MostPrefixes)
	})
	if err != nil {
		return changed, err
	}
	all := slices.Clone(set.Prefixes)
	for i := range made.Value {
		all = append(all, made.Value[i].Prefix())
	}
	p.mine = &routestore.Mine{Networks: own, Prefixes: sources.Outermost(all)}
	if len(p.mine.Prefixes) > mostMine {
		return changed, errTooMany
	}
	return changed, nil
}

// only returns what a kind looks at.
func (p *pass) only(kind string) *routestore.Mine {
	if slices.Contains(p.narrowed, kind) {
		return p.mine
	}
	return nil
}

// tidy closes what is open about routes of others, after somebody has narrowed
// what to look at.
func (d *Detector) tidy(ctx context.Context, p *pass) error {
	if len(p.narrowed) == 0 {
		return nil
	}
	open, err := d.meta.AnomaliesOf(ctx, p.narrowed)
	if err != nil {
		return err
	}
	var ids []int64
	for i := range open {
		if !concerns(&open[i], p.mine) {
			ids = append(ids, open[i].ID)
		}
	}
	return d.meta.CloseAnomalies(ctx, ids, "system")
}

// concerns tells whether an anomaly may be about the operator's own routes. One
// that names only some of its routes may be.
func concerns(a *metastore.Anomaly, s *routestore.Mine) bool {
	inside := func(route string) bool {
		x, err := netip.ParsePrefix(route)
		return err == nil && slices.ContainsFunc(s.Prefixes, func(o netip.Prefix) bool { return o.Bits() <= x.Bits() && o.Contains(x.Addr()) })
	}
	if a.NLRI != "" && (a.Family != "ipv4-unicast" && a.Family != "ipv6-unicast" || inside(a.NLRI)) {
		return true
	}
	var x struct {
		Origin    uint32   `json:"origin"`
		NewOrigin uint32   `json:"new_origin"`
		Known     []uint32 `json:"known_origins"`
		Leaker    uint32   `json:"leaker"`
		Leakers   []uint32 `json:"leakers"`
		Path      string   `json:"as_path"`
		Examples  []string `json:"examples"`
		Count     int      `json:"count"`
		Prefixes  int      `json:"prefixes"`
	}
	if err := json.Unmarshal(a.Details, &x); err != nil {
		return true
	}
	who := append(append([]uint32{x.Origin, x.NewOrigin, x.Leaker}, x.Known...), x.Leakers...)
	if path := strings.Fields(strings.Trim(x.Path, "[]")); len(path) > 0 {
		if n, err := strconv.ParseUint(path[len(path)-1], 10, 32); err == nil {
			who = append(who, uint32(n))
		}
	}
	return max(x.Count, x.Prefixes) > len(x.Examples) || slices.ContainsFunc(x.Examples, inside) ||
		slices.ContainsFunc(who, func(n uint32) bool {
			return n != 0 && slices.ContainsFunc(s.Networks, func(o routestore.ASNs) bool { return o.First <= n && n <= o.Last })
		})
}
