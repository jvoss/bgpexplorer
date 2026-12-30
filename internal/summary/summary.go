// Package summary prepares what takes a read of the whole live table, so that
// no page has to wait for one. Looking up routes never comes through here.
package summary

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"time"

	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Names of summaries. The others follow from what they are about.
const (
	Sizes   = "families"
	Targets = "targets"
)

// Limits of what one summary holds.
const (
	MostBuckets  = 200
	MostPrefixes = 200_000
	MostReached  = 20_000
)

var (
	families = []string{"ipv4-unicast", "ipv6-unicast", "ipv4-labeled", "ipv6-labeled", "vpnv4", "vpnv6", "l2vpn-vpls", "l2vpn-evpn"}
	internet = []string{"ipv4-unicast", "ipv6-unicast"}
	rankings = []routestore.Distribution{
		routestore.DistOriginAS, routestore.DistTransitAS, routestore.DistNextHop, routestore.DistCommunity, routestore.DistRouteTarget,
		routestore.DistPrefixLength, routestore.DistPathLength, routestore.DistEVPNType, routestore.DistVNI, routestore.DistNeighborAS,
	}
)

// Distribution names a ranking. An empty family means all together.
func Distribution(by routestore.Distribution, family string) string {
	return "distribution " + string(by) + " " + family
}

// Hops names what routers send to each next hop.
func Hops(family string) string { return "hops " + family }

// The answers about the operator's own networks carry these in their name, so
// that a change of them never shows an answer to another question.
func about(name string, own []routestore.ASNs) string {
	h := fnv.New64a()
	_, _ = fmt.Fprint(h, own)
	return fmt.Sprintf("%s %x", name, h.Sum64())
}

// Own names the prefixes of the operator's networks.
func Own(own []routestore.ASNs) string { return about("own", own) }

// Neighbors names the ranking of neighboring networks.
func Neighbors(family string, own []routestore.ASNs) string { return about("neighbors "+family, own) }

// Beyond names the networks behind the neighbors.
func Beyond(own []routestore.ASNs) string { return about("beyond", own) }

// Made is an answer and when it was counted.
type Made[T any] struct {
	Value T
	At    time.Time
}

// Read returns the newest summary. Only where there is none, as in a new
// installation, it counts.
func Read[T any](ctx context.Context, r *routestore.Store, name string, count func(context.Context) (T, error)) (Made[T], error) {
	var m Made[T]
	var err error
	if m.At, err = r.Summary(ctx, name, &m.Value); err != nil || !m.At.IsZero() {
		return m, err
	}
	m.At = time.Now()
	m.Value, err = count(ctx)
	return m, err
}

// Pause is how long to leave a summary alone that took some time to make. What
// is quick, as in a small or new network, comes again soon. From about one full
// table on it comes every so often: each reads all routes, there are many, and
// hardly anything has changed. In a very large network none takes more than a
// fifth of the time.
func Pause(took, every time.Duration) time.Duration {
	return max(min(max(1000*took, 15*time.Second), every), 4*took)
}

// Next is when to make a summary again. Whole minutes bring those that are quick
// together, so that one insert saves them all.
func Next(done time.Time, took, every time.Duration) time.Time {
	at := done.Add(Pause(took, every))
	if whole := at.Truncate(time.Minute); whole.Before(at) {
		return whole.Add(time.Minute)
	}
	return at
}

// Keeper makes summaries again and again, one at a time.
type Keeper struct {
	Routes *routestore.Store
	// Views are the copies that do not count.
	Views func(context.Context) ([]routestore.View, error)
	// Own are the operator's networks.
	Own  func(context.Context) ([]routestore.ASNs, error)
	next map[string]time.Time
}

type job struct {
	name  string
	every time.Duration
	make  func(context.Context) (map[string]any, error)
}

// Pages do not wait longer than this for what is counted already, while others
// that take long are still being made.
const holdBack = 10 * time.Second

// Run makes all summaries that are due, the most overdue first, and saves them
// together.
func (k *Keeper) Run(ctx context.Context, _ time.Time) error {
	if k.next == nil {
		k.next = map[string]time.Time{}
	}
	ctx = routestore.Background(ctx)
	jobs := k.jobs()
	var errs []error
	var made []routestore.Summary
	save := func() {
		if err := k.Routes.SaveSummaries(ctx, made...); err != nil {
			errs = append(errs, err)
		}
		made = nil
	}
	for ctx.Err() == nil {
		j := slices.MinFunc(jobs, func(a, b job) int { return k.next[a.name].Compare(k.next[b.name]) })
		start := time.Now()
		if k.next[j.name].After(start) {
			break
		}
		answers, err := j.make(ctx)
		for _, name := range slices.Sorted(maps.Keys(answers)) {
			made = append(made, routestore.Summary{Name: name, At: start, Value: answers[name]})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("summary of %s: %w", j.name, err))
		}
		k.next[j.name] = Next(time.Now(), time.Since(start), j.every)
		if len(made) > 0 && time.Since(made[0].At) >= holdBack {
			save()
		}
	}
	save()
	return errors.Join(errs...)
}

func one[T any](name string, v T, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	return map[string]any{name: v}, nil
}

func (k *Keeper) jobs() []job {
	js := []job{
		{"families", time.Minute, func(ctx context.Context) (map[string]any, error) {
			vs, err := k.Views(ctx)
			if err != nil {
				return nil, err
			}
			fs, err := k.Routes.Families(ctx, vs)
			return one(Sizes, fs, err)
		}},
		{"next hops", 2 * time.Minute, func(ctx context.Context) (map[string]any, error) {
			all, err := k.Routes.AllHopUses(ctx)
			return each(families, Hops, all, err)
		}},
		{"route targets", 2 * time.Minute, func(ctx context.Context) (map[string]any, error) {
			ts, err := k.Routes.RouteTargets(ctx, routestore.AllTargets)
			return one(Targets, ts, err)
		}},
		{"own prefixes", 5 * time.Minute, k.ours(func(ctx context.Context, own []routestore.ASNs) (map[string]any, error) {
			ps, err := k.Routes.OwnPrefixes(ctx, own, MostPrefixes)
			return one(Own(own), ps, err)
		})},
		{"networks beyond", 10 * time.Minute, k.ours(func(ctx context.Context, own []routestore.ASNs) (map[string]any, error) {
			rs, err := k.Routes.Beyond(ctx, own, MostReached)
			return one(Beyond(own), rs, err)
		})},
	}
	for _, family := range internet {
		js = append(js, job{"neighbors " + family, 5 * time.Minute, k.ours(func(ctx context.Context, own []routestore.ASNs) (map[string]any, error) {
			us, err := k.Routes.NeighborUses(ctx, family, own)
			return one(Neighbors(family, own), us, err)
		})})
	}
	for _, by := range rankings {
		js = append(js, job{string(by), 5 * time.Minute, func(ctx context.Context) (map[string]any, error) {
			all, err := k.Routes.Distributions(ctx, by, MostBuckets)
			return each(append([]string{""}, families...), func(family string) string { return Distribution(by, family) }, all, err)
		}})
	}
	return js
}

// each names the answers for several families. One without routes gets an empty
// answer, or somebody would have to count to find that out.
func each[T any](of []string, name func(string) string, all map[string][]T, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(of))
	for _, family := range of {
		out[name(family)] = append([]T{}, all[family]...)
	}
	return out, nil
}

func (k *Keeper) ours(f func(context.Context, []routestore.ASNs) (map[string]any, error)) func(context.Context) (map[string]any, error) {
	return func(ctx context.Context) (map[string]any, error) {
		own, err := k.Own(ctx)
		if err != nil {
			return nil, err
		}
		return f(ctx, own)
	}
}
