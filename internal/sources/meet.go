package sources

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jvoss/bgpexplorer/internal/asnames"
)

// Meeting is where a network can be met.
type Meeting struct {
	Exchanges map[int64]string   // Names of the exchanges of the network asked about.
	Members   map[uint32][]int64 // Which other networks are at them.
	Policies  map[uint32]string  // Peering policies, as far as they were asked for.
}

// ErrOff says that no source for this is on.
var ErrOff = errors.New("the source is off")

// ErrRefused says that the policy keeps the question inside.
var ErrRefused = errors.New("not a public AS number")

const (
	meetFor     = 24 * time.Hour
	meetRetry   = time.Minute
	maxPolicies = 300
	maxMeetings = 50
)

type meeting struct {
	until time.Time
	m     *Meeting
	err   error
}

// Meet says which networks are at the same exchanges as one, and what the
// wanted ones of them say about peering. Answers are kept for a day.
func (s *Set) Meet(ctx context.Context, asn uint32, wanted []uint32) (*Meeting, error) {
	l, err := s.policy.LookupPolicy(ctx)
	if err != nil {
		return nil, err
	}
	if !l.AllowPrivate && asnames.Reserved(asn) != "" {
		return nil, ErrRefused
	}
	for _, x := range s.all {
		db, ok := x.(*PeeringDB)
		if !ok || !slices.Contains(l.Enabled, x.Info().Name) {
			continue
		}
		s.meetMu.Lock() // One at a time, which also goes easy on the source.
		defer s.meetMu.Unlock()
		now := time.Now()
		if e, ok := s.meetings[asn]; ok && now.Before(e.until) {
			return e.m, e.err
		}
		if len(s.meetings) >= maxMeetings {
			clear(s.meetings)
		}
		m, err := meet(ctx, db, asn, wanted)
		s.asked.WithLabelValues(x.Info().Name, map[bool]string{true: Answered, false: Failed}[err == nil]).Inc()
		keep := meetFor
		if err != nil && !errors.Is(err, ErrUnknown) {
			keep = meetRetry
		}
		if ctx.Err() == nil {
			s.meetings[asn] = meeting{now.Add(keep), m, err}
		}
		return m, err
	}
	return nil, ErrOff
}

func meet(ctx context.Context, db *PeeringDB, asn uint32, wanted []uint32) (*Meeting, error) {
	exchanges, members, err := db.Meet(ctx, asn)
	if err != nil {
		return nil, fmt.Errorf("exchanges: %w", err)
	}
	some := slices.DeleteFunc(slices.Clone(wanted), func(n uint32) bool { return members[n] == nil })
	policies, err := db.Policies(ctx, some[:min(len(some), maxPolicies)])
	if err != nil {
		return nil, fmt.Errorf("policies: %w", err)
	}
	for _, ixs := range members {
		slices.SortFunc(ixs, func(a, b int64) int { return cmp.Compare(exchanges[a], exchanges[b]) })
	}
	return &Meeting{exchanges, members, policies}, nil
}
