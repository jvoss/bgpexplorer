package monitor

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/sources"
)

const (
	// maxNetwork is how many prefixes of one network are followed. Those with
	// more have to name what matters.
	maxNetwork = 1000
	// lookupsPerRun spares the sources. A network with more prefixes has its
	// turn over several runs, between which the live feed watches.
	lookupsPerRun = 20
	appearedFor   = time.Hour // How long a new prefix stays a finding.
	// Lists of what a network announces are some hours behind.
	announcedNow = 24 * time.Hour
	// A prefix that was gone for this long has been given up.
	givenUp = 7 * 24 * time.Hour
	// listed is how far back such lists go.
	listed = 14 * 24 * time.Hour
)

// looked is what sources last said about a prefix.
type looked struct {
	at      time.Time
	answers []sources.SourceAnswer
}

// recall reads what is known of the networks that the monitor follows.
func (r *run) recall() (err error) {
	if len(r.m.Config.Networks) == 0 {
		return nil
	}
	r.known, err = r.meta.MonitorNetworks(r.ctx, r.m.ID)
	return err
}

// prefixes are those that the monitor names, and those of its networks.
func (r *run) prefixes() []netip.Prefix {
	out := slices.Clone(r.m.Config.Prefixes)
	for _, ps := range r.known {
		for p := range ps {
			out = append(out, p)
		}
	}
	return out
}

// wants reports whether a prefix of a followed network matters: all do, unless
// the monitor names some.
func (r *run) wants(p netip.Prefix) bool {
	of := r.m.Config.Prefixes
	return len(of) == 0 || slices.ContainsFunc(of, func(o netip.Prefix) bool { return o.Bits() <= p.Bits() && o.Contains(p.Addr()) })
}

// learn adds prefixes to a network, as far as there is room.
func (r *run) learn(asn uint32, ps []netip.Prefix, since time.Time) error {
	known := r.known[asn]
	ps = ps[:min(len(ps), max(0, maxNetwork-len(known)))]
	if known != nil && len(ps) == 0 {
		return nil
	}
	add := metastore.NetworkPrefixes{}
	for _, p := range ps {
		add[p] = since
	}
	if err := r.meta.LearnPrefixes(r.ctx, r.m.ID, asn, add); err != nil {
		return err
	}
	if known == nil {
		if r.known == nil {
			r.known = map[uint32]metastore.NetworkPrefixes{}
		}
		r.known[asn] = add
		return nil
	}
	for p, t := range add {
		known[p] = t
	}
	return nil
}

// appeared reports prefixes that are new.
func (r *run) appeared() {
	for asn, ps := range r.known {
		for p, since := range ps {
			if !since.IsZero() && r.now.Sub(since) < appearedFor {
				r.add(fmt.Sprintf("the internet now sees %s from AS%d", p, asn), "", "", p.String(),
					map[string]any{"origin": asn, "since": since}, "network", "new", p.String(), strconv.FormatUint(uint64(asn), 10))
			}
		}
	}
}

// networks compares what is known of each network with what sources list.
func (r *run) networks() error { //nolint:gocyclo // one case after the other
	var trouble error
	for _, asn := range r.m.Config.Networks {
		answers, err := r.out.Network(r.ctx, asn)
		if err != nil {
			return err
		}
		known, started := r.known[asn]
		answered := false
		for i := range answers {
			a := &answers[i]
			if a.State == sources.Refused {
				trouble = bad("AS%d may not be looked up outside: %s", asn, a.Problem)
			}
			if a.State != sources.Answered {
				continue
			}
			answered = true
			if err := r.list(asn, known, started, a.Network); err != nil {
				trouble = err
			}
			known, started = r.known[asn]
		}
		if !answered && !started && trouble == nil {
			trouble = bad("Nobody could say what AS%d announces. Turn on RIPEstat under Outside sources, or check its state.", asn)
		}
	}
	return trouble
}

// list takes in one list of prefixes. The first one is where the monitor starts,
// so nothing on it is news.
func (r *run) list(asn uint32, known metastore.NetworkPrefixes, started bool, all []sources.Announced) error {
	var add, gone []netip.Prefix
	last := map[netip.Prefix]time.Time{}
	for _, x := range all {
		last[x.Prefix] = x.Last
		if _, ok := known[x.Prefix]; !ok && r.now.Sub(x.Last) < announcedNow && r.wants(x.Prefix) {
			add = append(add, x.Prefix)
		}
	}
	if !started {
		if len(add) > maxNetwork {
			return bad("AS%d announces more than %d prefixes. Name the ranges that matter under My prefixes.", asn, maxNetwork)
		}
		return r.learn(asn, add, time.Time{})
	}
	for p, since := range known {
		seen, ok := last[p]
		// An empty list says that something is wrong with the list.
		if (ok && r.now.Sub(seen) > givenUp) || (!ok && len(all) > 0 && r.now.Sub(since) > listed) {
			gone = append(gone, p)
		}
	}
	if len(gone) > 0 {
		if err := r.meta.ForgetPrefixes(r.ctx, r.m.ID, asn, gone); err != nil {
			return err
		}
		for _, p := range gone {
			delete(known, p)
			delete(r.mem.looked, p)
		}
	}
	return r.learn(asn, add, r.now)
}

// look asks about the prefixes that the monitor names, and about those of its
// networks in turn. Those that too few see come first, so that their return is
// noticed.
func (r *run) look() (fresh map[netip.Prefix]bool, err error) {
	named := r.m.Config.Prefixes
	var turn []netip.Prefix
	for _, p := range r.prefixes() {
		if !slices.Contains(named, p) && !slices.Contains(turn, p) {
			turn = append(turn, p)
		}
	}
	slices.SortFunc(turn, func(a, b netip.Prefix) int { return r.mem.looked[a].at.Compare(r.mem.looked[b].at) })
	low := slices.DeleteFunc(slices.Clone(turn), func(p netip.Prefix) bool { return !r.low(p) })
	turn = append(low[:min(len(low), lookupsPerRun/2)], turn...)
	fresh = map[netip.Prefix]bool{}
	ask := slices.Clone(named)
	for _, p := range turn {
		if len(ask) >= len(named)+lookupsPerRun {
			break
		}
		if !slices.Contains(ask, p) {
			ask = append(ask, p)
		}
	}
	got := make([]looked, len(ask))
	var g errgroup.Group
	g.SetLimit(parallel)
	for i, p := range ask {
		g.Go(func() (err error) {
			got[i].at = r.now
			got[i].answers, err = r.out.Prefix(r.ctx, p)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err //nolint:wrapcheck // as above
	}
	keep := map[netip.Prefix]looked{}
	for _, p := range turn {
		if l, ok := r.mem.looked[p]; ok {
			keep[p] = l
		}
	}
	for i, p := range ask {
		keep[p], fresh[p] = got[i], true
	}
	r.mem.looked = keep
	return fresh, nil
}

// low reports whether a source said that too few see a prefix.
func (r *run) low(p netip.Prefix) bool {
	return slices.ContainsFunc(r.mem.looked[p].answers, func(a sources.SourceAnswer) bool {
		return a.State == sources.Answered && a.Prefix != nil && a.Prefix.Total > 0 && share(a.Prefix) < r.m.Config.MinVisibility
	})
}

func share(x *sources.PublicPrefix) float64 { return float64(x.Seeing) / float64(x.Total) * 100 }

// ordered lists what was looked up, so that findings come in the same order.
func (m *memory) ordered() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(m.looked))
	for p := range m.looked {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	return out
}
