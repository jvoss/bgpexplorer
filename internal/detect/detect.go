// Package detect looks for routing anomalies in recently stored changes.
package detect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/bogons"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

// Severities.
const (
	Critical = "critical"
	Warning  = "warning"
	Info     = "info"
)

// Anomaly kinds.
const (
	KindOriginChange   = "origin-change"
	KindSubPrefix      = "sub-prefix-origin"
	KindRPKIInvalid    = "rpki-invalid"
	KindRouteLeak      = "route-leak"
	KindHygiene        = "filter-hygiene"
	KindFlapping       = "route-flapping"
	KindNoise          = "attribute-churn"
	KindStorm          = "update-storm"
	KindMassWithdrawal = "mass-withdrawal"
	KindTableGrowth    = "table-growth"
	KindDefaultLost    = "default-route-lost"
	KindMACFlap        = "mac-flapping"
	KindDuplicateIP    = "duplicate-ip"
	KindCustomerLeak   = "customer-leak"
	KindUnknownTarget  = "unknown-route-target"
	KindSessionDown    = "session-down"
	KindSessionFlap    = "session-flapping"
	KindCollectorDown  = "collector-offline"
	KindEgressShift    = "egress-shift"
	KindEgressDown     = "egress-down"
	KindOutlier        = "location-outlier"
	KindOwnInvalid     = "own-prefix-invalid"
	KindOwnUncovered   = "own-prefix-uncovered"
	KindPathInvalid    = "aspa-invalid"
	KindUnassigned     = "unassigned-space"
)

// Kinds lists every kind.
func Kinds() []string { return append(slices.Clone(ongoing), events...) }

// Conditions that hold until they stop are recorded on every pass and resolve
// soon after. One-time events stay open for a day so that someone sees them.
var ongoing = []string{KindFlapping, KindNoise, KindStorm, KindMACFlap, KindDuplicateIP, KindCustomerLeak, KindUnknownTarget, KindSessionDown, KindSessionFlap, KindCollectorDown, KindEgressDown, KindOutlier, KindOwnInvalid, KindOwnUncovered}
var events = []string{KindOriginChange, KindSubPrefix, KindRPKIInvalid, KindRouteLeak, KindHygiene, KindMassWithdrawal, KindTableGrowth, KindDefaultLost, KindEgressShift, KindPathInvalid, KindUnassigned}

// manyRoutes is how many unstable routes are reported one by one, for each kind.
const manyRoutes = 200

// manyTargets is how many unknown route targets are reported one by one.
const manyTargets = 25

const (
	ongoingQuiet = 10 * time.Minute
	eventQuiet   = 24 * time.Hour
	// Changes become visible after collectors flush and the server stores them.
	ingestDelay = 5 * time.Second
	// The first pass after a restart looks this far back. Fingerprints keep
	// it from reporting the same thing twice.
	catchUp = 10 * time.Minute
	// farthest bounds the window of a check that failed for long.
	farthest = 6 * time.Hour
)

// Config tunes the detectors.
type Config struct {
	// CollectorGrace is how long a collector may be away. Heartbeats arrive
	// twice a minute, and a server restart takes seconds.
	CollectorGrace time.Duration
	TransitFree    []uint32
	FlapChanges    uint64        // Changes of one path...
	FlapWindow     time.Duration // ...within this time.
	StormPerMinute float64
	MinRoutes      uint64 // Smaller tables do not raise size anomalies.
	MACMoves       int
	MACWindow      time.Duration
}

// DefaultConfig holds the shipped thresholds. The MAC values are the defaults
// of RFC 7432 section 15.1.
func DefaultConfig() Config {
	return Config{CollectorGrace: time.Minute,
		TransitFree: []uint32{174, 701, 1299, 2914, 3257, 3320, 3356, 3491, 5511, 6453, 6461, 6762, 6830, 7018, 12956},
		FlapChanges: 10, FlapWindow: 10 * time.Minute, StormPerMinute: 1000, MinRoutes: 100, MACMoves: 5, MACWindow: 180 * time.Second,
	}
}

// Detector runs every check over consecutive time windows.
type Detector struct {
	routes *routestore.Store
	meta   *metastore.Store
	rpki   *rpki.Validator
	bogons *bogons.Set
	cfg    Config
	log    *slog.Logger
	last   map[string]time.Time // When each check looked last.
	egress egressMemory
	own    ownMemory
	tidied time.Time // Up to which change of the scope.
}

// New returns a detector.
func New(r *routestore.Store, m *metastore.Store, v *rpki.Validator, b *bogons.Set, cfg Config, log *slog.Logger) *Detector {
	return &Detector{routes: r, meta: m, rpki: v, bogons: b, cfg: cfg, log: log, last: map[string]time.Time{}, tidied: time.Now().Add(-5 * time.Minute)}
}

type check struct {
	name string
	// kinds it can find. With all of them off, it does not run.
	kinds []string
	run   func(ctx context.Context, p *pass) error
}

// pass is one run over one window.
type pass struct {
	from, to time.Time
	peers    map[string]metastore.Peer
	found    []metastore.Anomaly
	off      map[string]bool
	narrowed []string         // Kinds that look only at...
	mine     *routestore.Mine // ...these routes.
}

func (p *pass) add(a metastore.Anomaly, details map[string]any, id ...string) {
	if p.off[a.Kind] {
		return
	}
	b, err := json.Marshal(details)
	if err != nil {
		b = []byte("{}")
	}
	a.Details, a.LastSeen = b, p.to
	a.Fingerprint = a.Kind + "|" + strings.Join(id, "|")
	p.found = append(p.found, a)
}

// repeated reports a finding that another collector's copy of the same view
// brings up as well.
func (p *pass) repeated(collector, id string) bool {
	x, ok := p.peers[collector+"/"+id]
	return ok && x.Standby()
}

func (p *pass) peerName(collector, id string) string {
	if x, ok := p.peers[collector+"/"+id]; ok {
		return x.RouterName
	}
	return "a peer that is no longer known"
}

// source names a peer as the source of routes: a router, or for BMP one neighbor
// of it.
func (p *pass) source(collector, id string) string {
	x, ok := p.peers[collector+"/"+id]
	if n := x.Neighbor(); ok && n != "" {
		if strings.HasPrefix(x.RIB, "adj-out") {
			return x.RouterName + " towards " + n
		}
		return n + " at " + x.RouterName
	}
	return p.peerName(collector, id)
}

// Run performs one pass. A failing check does not stop the others.
func (d *Detector) Run(ctx context.Context, now time.Time) error {
	p := &pass{to: now.Add(-ingestDelay), peers: map[string]metastore.Peer{}, off: map[string]bool{}}
	peers, err := d.meta.Peers(ctx)
	if err != nil {
		return err
	}
	for i := range peers {
		p.peers[peers[i].Collector+"/"+peers[i].ID] = peers[i]
	}
	kinds, err := d.meta.AnomalyKinds(ctx)
	if err != nil {
		return err
	}
	for _, k := range kinds {
		p.off[k.Kind] = !k.Enabled
	}
	var errs []error
	changed, unclear := d.narrow(ctx, p, kinds)
	if unclear != nil {
		errs = append(errs, fmt.Errorf("whose routes to look at: %w", unclear))
	}
	var looked []string // Kinds that somebody looked for.
	var done []string
	for _, c := range []check{
		{"origins", []string{KindOriginChange, KindSubPrefix}, d.origins},
		{"rpki", []string{KindRPKIInvalid}, d.invalid},
		{"leaks", []string{KindRouteLeak}, d.leaks},
		{"hygiene", []string{KindHygiene}, d.hygiene},
		{"flapping", []string{KindFlapping, KindNoise}, d.flapping},
		{"storms", []string{KindStorm}, d.storms},
		{"sizes", []string{KindMassWithdrawal, KindTableGrowth}, d.sizes},
		{"defaults", []string{KindDefaultLost}, d.defaults},
		{"mac moves", []string{KindMACFlap}, d.macMoves},
		{"duplicate addresses", []string{KindDuplicateIP}, d.duplicateIPs},
		{"targets", []string{KindCustomerLeak, KindUnknownTarget}, d.targets},
		{"sessions", []string{KindSessionDown, KindSessionFlap, KindCollectorDown}, d.sessions},
		{"egress", []string{KindEgressShift, KindEgressDown, KindOutlier}, d.egresses},
		{"own prefixes", []string{KindOwnInvalid, KindOwnUncovered}, d.ownPrefixes},
		{"paths", []string{KindPathInvalid}, d.paths},
		{"unassigned space", []string{KindUnassigned}, d.unassigned},
	} {
		if !slices.ContainsFunc(c.kinds, func(k string) bool { return !p.off[k] }) {
			continue
		}
		if unclear != nil && slices.ContainsFunc(c.kinds, func(k string) bool { return slices.Contains(Scoped, k) }) {
			continue // Rather later than about everybody.
		}
		p.from = p.to.Add(-catchUp)
		if t, ok := d.last[c.name]; ok {
			p.from = later(t, p.to.Add(-farthest))
		}
		switch err := c.run(ctx, p); {
		case errors.Is(err, errNoData):
		case err != nil:
			errs = append(errs, fmt.Errorf("check %s: %w", c.name, err))
			continue
		default:
			looked = append(looked, c.kinds...)
		}
		done = append(done, c.name)
	}
	created, err := d.meta.RecordAnomalies(ctx, p.found)
	if err != nil {
		return errors.Join(append(errs, err)...) // The windows are retried.
	}
	if created > 0 {
		d.log.Info("found anomalies", "new", created)
	}
	for _, name := range done {
		d.last[name] = p.to
	}
	if unclear == nil && changed.After(d.tidied) {
		if err := d.tidy(ctx, p); err != nil {
			errs = append(errs, err)
		} else {
			d.tidied = changed
		}
	}
	// Of what nobody could look for, nobody knows whether it is over.
	over := slices.DeleteFunc(slices.Clone(ongoing), func(k string) bool { return !slices.Contains(looked, k) })
	return errors.Join(append(errs, d.meta.ResolveQuiet(ctx, over, ongoingQuiet), d.meta.ResolveQuiet(ctx, events, eventQuiet))...)
}

// errNoData says that a check has nothing to compare with at the moment.
var errNoData = errors.New("no data")

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (d *Detector) origins(ctx context.Context, p *pass) error {
	changes, err := d.routes.NewOrigins(ctx, p.from, p.to, p.only(KindOriginChange))
	if err != nil {
		return err
	}
	for i := range changes {
		d.originChange(p, &changes[i], KindOriginChange,
			fmt.Sprintf("%s is now originated by AS%d, previously %s", changes[i].Prefix(), changes[i].Origin, asList(changes[i].Known)))
	}
	own, err := OwnNetworks(ctx, d.meta)
	if err != nil {
		return err
	}
	specifics, err := d.routes.NewSpecifics(ctx, p.from, p.to, own, p.only(KindSubPrefix))
	if err != nil {
		return err
	}
	for i := range specifics {
		c := &specifics[i]
		d.originChange(p, c, KindSubPrefix, fmt.Sprintf("AS%d announces %s inside %s of %s", c.Origin, c.Prefix(), c.Parent(), asList(c.Known)))
	}
	return nil
}

// originChange grades by RPKI: a ROA settles whether the new origin is allowed.
func (d *Detector) originChange(p *pass, c *routestore.OriginChange, kind, title string) {
	state := rpki.Unknown
	if !p.off[KindRPKIInvalid] { // Whoever turns it off does not trust or use it.
		state, _ = d.rpki.Validate(c.Prefix(), c.Origin)
	}
	severity := Warning
	switch state {
	case rpki.Invalid:
		severity = Critical
	case rpki.Valid:
		severity = Info
	default:
	}
	p.add(metastore.Anomaly{Kind: kind, Severity: severity, Title: title, Family: c.Family, NLRI: c.Prefix().String(), Collector: c.Collector, PeerID: c.PeerID},
		map[string]any{"new_origin": c.Origin, "known_origins": c.Known, "as_path": c.Path, "covering_prefix": c.Parent().String(), "rpki": state},
		c.Prefix().String(), asn(c.Origin))
}

func asn(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

func asList(as []uint32) string {
	parts := make([]string, 0, 3)
	for i, a := range as {
		if i == 3 {
			parts = append(parts, "others")
			break
		}
		parts = append(parts, fmt.Sprintf("AS%d", a))
	}
	return strings.Join(parts, ", ")
}

func (d *Detector) invalid(ctx context.Context, p *pass) error {
	if n, _ := d.rpki.Status(); n == 0 {
		return nil
	}
	pairs, err := d.routes.OriginPairs(ctx, p.from, p.to, p.only(KindRPKIInvalid), 500000)
	if err != nil {
		return err
	}
	// One per origin. Hundreds of routers that carry the same route are one problem.
	type finding struct {
		first             *routestore.OriginPair
		prefixes, routers map[string]bool
	}
	found := map[uint32]*finding{}
	for i := range pairs {
		x := &pairs[i]
		pfx := netip.PrefixFrom(x.Addr.Unmap(), int(x.Len))
		if st, _ := d.rpki.Validate(pfx, x.Origin); st != rpki.Invalid || p.repeated(x.Collector, x.PeerID) {
			continue
		}
		f := found[x.Origin]
		if f == nil {
			f = &finding{x, map[string]bool{}, map[string]bool{}}
			found[x.Origin] = f
		}
		f.prefixes[pfx.String()] = true
		f.routers[p.peerName(x.Collector, x.PeerID)] = true
	}
	for origin, f := range found {
		title := fmt.Sprintf("AS%d announces %s that RPKI forbids", origin, plural(len(f.prefixes), "prefix", "prefixes"))
		if origin == 0 {
			title = fmt.Sprintf("RPKI forbids %s whose AS path ends in a set, so that nobody can tell the origin", plural(len(f.prefixes), "prefix", "prefixes"))
		}
		p.add(metastore.Anomaly{Kind: KindRPKIInvalid, Severity: Warning, Collector: f.first.Collector, PeerID: f.first.PeerID, Title: title},
			map[string]any{"origin": origin, "prefixes": len(f.prefixes), "examples": some(f.prefixes), "accepted_by": len(f.routers), "routers": some(f.routers)}, asn(origin))
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "a " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// some returns the first few names in order, enough to look into.
func some(names map[string]bool) []string {
	s := slices.Sorted(maps.Keys(names))
	return s[:min(len(s), 10)]
}

func (d *Detector) leaks(ctx context.Context, p *pass) error {
	ls, err := d.routes.Leaks(ctx, p.from, p.to, d.cfg.TransitFree, p.only(KindRouteLeak))
	for _, l := range ls {
		p.add(metastore.Anomaly{Kind: KindRouteLeak, Severity: Critical, Collector: l.Collector, PeerID: l.PeerID,
			Title: fmt.Sprintf("Route leak by AS%d, between two of the largest networks", l.Leaker)},
			map[string]any{"leaker": l.Leaker, "count": l.Count, "examples": l.Examples, "as_path": l.Path}, asn(l.Leaker))
	}
	return err
}

var hygieneTitles = map[string]string{
	"bogon-prefix": "announces reserved address space",
	"bogon-asn":    "announces paths with private or reserved AS numbers",
	"too-specific": "announces prefixes longer than /24 or /48",
	"long-path":    "announces AS paths of 50 hops or more",
}

func (d *Detector) hygiene(ctx context.Context, p *pass) error {
	hs, err := d.routes.HygieneIssues(ctx, p.from, p.to)
	for _, h := range hs {
		if p.repeated(h.Collector, h.PeerID) {
			continue
		}
		p.add(metastore.Anomaly{Kind: KindHygiene, Severity: Info, Family: h.Family, Collector: h.Collector, PeerID: h.PeerID,
			Title: p.source(h.Collector, h.PeerID) + " " + hygieneTitles[h.Rule]},
			map[string]any{"rule": h.Rule, "count": h.Count, "examples": h.Examples}, h.Rule, h.Collector, h.PeerID, h.Family)
	}
	return err
}

var evpnIP = regexp.MustCompile(`^\[5\]:\[\d+\]:\[(\d+)\]:\[(.+)\]$|^\[2\]:\[\d+\]:\[48\]:\[([^\]]+)\](?::\[\d+\]:\[(.+)\])?$`)

// plain writes EVPN routes for IP prefixes and hosts the way people say them.
func plain(nlri string) string {
	switch m := evpnIP.FindStringSubmatch(nlri); {
	case m == nil:
		return nlri
	case m[2] != "":
		return m[2] + "/" + m[1]
	case m[4] != "":
		return m[4] + " (" + m[3] + ")"
	default:
		return m[3]
	}
}

// listed names the first few of several things.
func listed(names []string) string {
	const most = 3
	if len(names) > most {
		names = append(slices.Clone(names[:most-1]), fmt.Sprintf("%d more attributes", len(names)-most+1))
	}
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return strings.Join(names, "")
}

// flapping reports routes that keep changing. Those that only change what they
// carry, such as communities, move no traffic but keep every router busy.
func (d *Detector) flapping(ctx context.Context, p *pass) error {
	if a, b := p.only(KindFlapping), p.only(KindNoise); a != b {
		return errors.Join(d.unstable(ctx, p, a, KindFlapping), d.unstable(ctx, p, b, KindNoise))
	}
	return d.unstable(ctx, p, p.only(KindFlapping), KindFlapping, KindNoise)
}

func (d *Detector) unstable(ctx context.Context, p *pass, only *routestore.Mine, kinds ...string) error {
	fs, err := d.routes.Flappers(ctx, p.to.Add(-d.cfg.FlapWindow), d.cfg.FlapChanges, only, nil, 5*manyRoutes)
	minutes := int(d.cfg.FlapWindow.Minutes())
	n := map[string]int{}
	for _, f := range fs {
		a := metastore.Anomaly{Kind: KindFlapping, Severity: Warning, Family: f.Family, NLRI: f.NLRI, RD: f.RD,
			Title: fmt.Sprintf("%s changed %d times in %d minutes", plain(f.NLRI), f.Changes, minutes)}
		details := map[string]any{"changes": f.Changes, "withdrawals": f.Withdraws, "peers": f.Peers}
		if moves := f.Changes - min(f.Changes, f.SamePath); moves < d.cfg.FlapChanges && f.SamePath > moves {
			a.Kind, a.Severity = KindNoise, Info
			a.Title = fmt.Sprintf("%s had its %s changed %d times in %d minutes without a new path", plain(f.NLRI), listed(f.Attributes), f.SamePath, minutes)
			details = map[string]any{"changes": f.Changes, "changes_without_a_new_path": f.SamePath, "changing": f.Attributes, "peers": f.Peers}
		}
		if n[a.Kind]++; n[a.Kind] <= manyRoutes && slices.Contains(kinds, a.Kind) {
			p.add(a, details, f.Family, f.RD, f.NLRI)
		}
	}
	return err
}

// settling reports a peer whose session is down or new, when its table is
// expected to change. The session has its own anomaly, unless its collector was
// revoked or removed on purpose.
func (p *pass) settling(collector, id string) bool {
	x, ok := p.peers[collector+"/"+id]
	return !ok || (!x.Up || p.to.Sub(x.Since) < 15*time.Minute)
}

func (d *Detector) storms(ctx context.Context, p *pass) error {
	ss, err := d.routes.Storms(ctx, p.to, d.cfg.StormPerMinute)
	for _, s := range ss {
		if p.settling(s.Collector, s.PeerID) || p.repeated(s.Collector, s.PeerID) {
			continue
		}
		p.add(metastore.Anomaly{Kind: KindStorm, Severity: Warning, Collector: s.Collector, PeerID: s.PeerID,
			Title: fmt.Sprintf("%s sends %.0f changes per minute, normally %.0f", p.source(s.Collector, s.PeerID), s.Current, s.Mean)},
			map[string]any{"per_minute": s.Current, "mean": s.Mean, "deviation": s.Deviation}, s.Collector, s.PeerID)
	}
	return err
}

func (d *Detector) sizes(ctx context.Context, p *pass) error {
	cs, err := d.routes.SizeChanges(ctx, p.to, 10*time.Minute, d.cfg.MinRoutes)
	for _, c := range cs {
		if p.settling(c.Collector, c.PeerID) || p.repeated(c.Collector, c.PeerID) {
			continue
		}
		kind, severity, verb := KindMassWithdrawal, Critical, "fell"
		if c.After > c.Before {
			kind, severity, verb = KindTableGrowth, Warning, "grew"
		}
		p.add(metastore.Anomaly{Kind: kind, Severity: severity, Family: c.Family, Collector: c.Collector, PeerID: c.PeerID,
			Title: fmt.Sprintf("%s routes from %s %s from %d to %d", c.Family, p.source(c.Collector, c.PeerID), verb, c.Before, c.After)},
			map[string]any{"before": c.Before, "after": c.After}, c.Collector, c.PeerID, c.Family)
	}
	return err
}

func (d *Detector) defaults(ctx context.Context, p *pass) error {
	ds, err := d.routes.LostDefaults(ctx, p.from, p.to)
	for _, x := range ds {
		if p.settling(x.Collector, x.PeerID) {
			continue
		}
		p.add(metastore.Anomaly{Kind: KindDefaultLost, Severity: Warning, Family: x.Family, NLRI: x.NLRI, RD: x.RD, Collector: x.Collector, PeerID: x.PeerID,
			Title: p.peerName(x.Collector, x.PeerID) + " has lost its default route"}, map[string]any{}, p.peerName(x.Collector, x.PeerID), x.Family, x.RD, x.NLRI)
	}
	return err
}

func (d *Detector) macMoves(ctx context.Context, p *pass) error {
	ms, err := d.routes.MACMoves(ctx, p.to, d.cfg.MACWindow, d.cfg.MACMoves)
	for _, m := range ms {
		p.add(metastore.Anomaly{Kind: KindMACFlap, Severity: Critical, Family: "l2vpn-evpn",
			Title: fmt.Sprintf("MAC %s moved %d times between %d VTEPs", m.MAC, m.Moves, len(m.NextHops))},
			map[string]any{"mac": m.MAC, "route_target": m.RT, "moves": m.Moves, "next_hops": m.NextHops}, m.MAC, m.RT)
	}
	return err
}

func (d *Detector) duplicateIPs(ctx context.Context, p *pass) error {
	ds, err := d.routes.DuplicateIPs(ctx)
	for _, x := range ds {
		ip := x.Addr.Unmap().String()
		p.add(metastore.Anomaly{Kind: KindDuplicateIP, Severity: Warning, Family: "l2vpn-evpn",
			Title: fmt.Sprintf("%s is claimed by %d MAC addresses", ip, len(x.MACs))},
			map[string]any{"ip": ip, "route_target": x.RT, "macs": x.MACs, "next_hops": x.NextHops}, ip, x.RT)
	}
	return err
}

// targets compares live route targets with the catalog.
func (d *Detector) targets(ctx context.Context, p *pass) error {
	vrfs, err := d.meta.VRFs(ctx)
	if err != nil || len(vrfs) == 0 {
		return err
	}
	known, owner := map[string]bool{}, map[string]metastore.VRF{}
	for _, v := range vrfs {
		for _, t := range append(slices.Clone(v.Import), v.Export...) {
			known[t] = true
		}
		for _, t := range v.Export {
			owner[t] = v
		}
	}
	made, err := summary.Read(ctx, d.routes, summary.Targets, func(ctx context.Context) ([]routestore.TargetUse, error) {
		return d.routes.RouteTargets(ctx, routestore.AllTargets)
	})
	if err != nil {
		return err
	}
	use := slices.DeleteFunc(made.Value, func(u routestore.TargetUse) bool { return known[u.RouteTarget] })
	if len(use) > manyTargets { // The catalog is incomplete. One finding says so better than thousands.
		examples := make([]string, manyTargets)
		for i := range examples {
			examples[i] = use[i].RouteTarget
		}
		p.add(metastore.Anomaly{Kind: KindUnknownTarget, Severity: Info, Title: fmt.Sprintf("%d route targets are not in the VRF catalog", len(use))},
			map[string]any{"count": len(use), "examples": examples}, "many")
		use = nil
	}
	for _, u := range use {
		p.add(metastore.Anomaly{Kind: KindUnknownTarget, Severity: Info, Title: fmt.Sprintf("Route target %s is not in the VRF catalog", u.RouteTarget)},
			map[string]any{"route_target": u.RouteTarget, "routes": u.Routes, "families": u.Families, "rds": u.RDs, "next_hops": u.NextHops}, u.RouteTarget)
	}
	rds, err := d.routes.RDTargets(ctx)
	if err != nil {
		return err
	}
	for _, r := range rds {
		customers, names := map[string]bool{}, map[string]bool{}
		for _, t := range r.Targets {
			if v, ok := owner[t]; ok && v.Customer != "" {
				customers[v.Customer], names[v.Name] = true, true
			}
		}
		if len(customers) < 2 {
			continue
		}
		cs, vs := sorted(customers), sorted(names)
		p.add(metastore.Anomaly{Kind: KindCustomerLeak, Severity: Critical, RD: r.RD,
			Title: fmt.Sprintf("RD %s exports into VRFs of %s", r.RD, strings.Join(cs, " and "))},
			map[string]any{"route_targets": r.Targets, "vrfs": vs, "customers": cs, "next_hops": r.NextHops}, r.RD)
	}
	return nil
}

func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (d *Detector) sessions(ctx context.Context, p *pass) error {
	for _, x := range p.peers {
		if !x.Up {
			severity, title := Critical, x.Session()+" is down"
			if x.Neighbor() != "" { // The router is fine. One of many neighbors is not.
				severity = Warning
			}
			if x.LiveCopies > 0 {
				severity, title = Warning, fmt.Sprintf("%s lost its session with collector %s. Another collector still sees it", x.RouterName, x.Collector)
			}
			p.add(metastore.Anomaly{Kind: KindSessionDown, Severity: severity, Collector: x.Collector, PeerID: x.ID, Title: title},
				map[string]any{"reason": x.DownReason, "since": x.Since, "address": x.Address}, x.Collector, x.ID)
		}
	}
	evs, err := d.meta.PeerEvents(ctx, p.to.Add(-30*time.Minute), "", "", 0, 10000)
	if err != nil {
		return err
	}
	downs := map[string]int{}
	for i := range evs {
		if !evs[i].Up {
			downs[evs[i].Collector+"/"+evs[i].PeerID]++
		}
	}
	for k, n := range downs {
		if x, ok := p.peers[k]; ok && n >= 3 {
			p.add(metastore.Anomaly{Kind: KindSessionFlap, Severity: Warning, Collector: x.Collector, PeerID: x.ID,
				Title: fmt.Sprintf("%s went down %d times in 30 minutes", x.Session(), n)},
				map[string]any{"count": n, "last_reason": x.DownReason}, k)
		}
	}
	cs, err := d.meta.Collectors(ctx)
	for _, c := range cs {
		// Collectors reconnect within seconds when a server restarts.
		if !c.Connected && !c.Revoked && time.Since(c.LastSeen) >= d.cfg.CollectorGrace {
			p.add(metastore.Anomaly{Kind: KindCollectorDown, Severity: Critical, Collector: c.ID, Title: fmt.Sprintf("Collector %s is offline", c.ID)},
				map[string]any{"last_seen": c.LastSeen}, c.ID)
		}
	}
	return err
}

// ROAs returns how many route origin authorizations are in use, and since when.
func (d *Detector) ROAs() (int, time.Time) { return d.rpki.Status() }
