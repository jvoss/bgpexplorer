// Package rpki validates route origins (RFC 6811) and AS paths (ASPA) against
// validated payloads exported as JSON by rpki-client, Routinator or OctoRPKI.
package rpki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/jvoss/bgpexplorer/internal/rtarget"

	"github.com/jvoss/bgpexplorer/internal/fetch"
)

// State is the result of validating a route's origin.
type State string

// Validation states. Unknown means no data is loaded, which is different from
// NotFound: data is loaded and no ROA covers the prefix.
const (
	Valid    State = "valid"
	Invalid  State = "invalid"
	NotFound State = "not-found"
	Unknown  State = "unknown"
)

// ROA is one validated payload.
type ROA struct {
	ASN       uint32       `json:"asn"`
	Prefix    netip.Prefix `json:"prefix"`
	MaxLength int          `json:"max_length"`
	TA        string       `json:"trust_anchor,omitempty"`
}

type table struct {
	roas   map[netip.Prefix][]ROA
	aspas  map[uint32]map[uint32]bool // Providers by customer.
	count  int
	loaded time.Time
}

// Validator answers origin validation queries. The zero value has no data.
type Validator struct {
	cur atomic.Pointer[table]
}

// Load replaces the data from a JSON export.
func (v *Validator) Load(r io.Reader) error {
	var doc struct {
		ROAs []struct {
			ASN       any    `json:"asn"` // A number or "AS64496", by exporter.
			Prefix    string `json:"prefix"`
			MaxLength int    `json:"maxLength"`
			TA        string `json:"ta"`
		} `json:"roas"`
		ASPAs []struct {
			Customer  any   `json:"customer_asid"` // rpki-client.
			Customer2 any   `json:"customer"`      // Routinator.
			Providers []any `json:"providers"`
		} `json:"aspas"`
	}
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("decode ROA export: %w", err)
	}
	if len(doc.ROAs) == 0 {
		return errors.New("ROA export is empty")
	}
	t := &table{roas: make(map[netip.Prefix][]ROA, len(doc.ROAs)), aspas: make(map[uint32]map[uint32]bool, len(doc.ASPAs)), loaded: time.Now()}
	for _, x := range doc.ROAs {
		p, err := netip.ParsePrefix(x.Prefix)
		if err != nil {
			return fmt.Errorf("decode ROA prefix: %w", err)
		}
		asn, err := rtarget.ParseASN(fmt.Sprint(x.ASN))
		if err != nil {
			return fmt.Errorf("decode ROA: %w", err)
		}
		p = p.Masked()
		t.roas[p] = append(t.roas[p], ROA{ASN: asn, Prefix: p, MaxLength: max(x.MaxLength, p.Bits()), TA: x.TA})
		t.count++
	}
	for _, x := range doc.ASPAs {
		c := x.Customer
		if c == nil {
			c = x.Customer2
		}
		customer, err := rtarget.ParseASN(fmt.Sprint(c))
		if err != nil {
			return fmt.Errorf("decode ASPA: %w", err)
		}
		if t.aspas[customer] == nil {
			t.aspas[customer] = map[uint32]bool{}
		}
		for _, p := range x.Providers {
			asn, err := rtarget.ParseASN(fmt.Sprint(p))
			if err != nil {
				return fmt.Errorf("decode ASPA: %w", err)
			}
			t.aspas[customer][asn] = true
		}
	}
	v.cur.Store(t)
	return nil
}

// Status describes the loaded data.
func (v *Validator) Status() (count int, loaded time.Time) {
	if t := v.cur.Load(); t != nil {
		return t.count, t.loaded
	}
	return 0, time.Time{}
}

// Validate checks an origin and returns the ROAs that cover the prefix. An
// origin of zero, from an AS_SET or an empty path, matches no ROA.
func (v *Validator) Validate(p netip.Prefix, origin uint32) (State, []ROA) {
	t := v.cur.Load()
	if t == nil || !p.IsValid() {
		return Unknown, nil
	}
	p = p.Masked()
	var covering []ROA
	state := NotFound
	for n := p.Bits(); n >= 0; n-- {
		c, err := p.Addr().Prefix(n)
		if err != nil {
			break
		}
		for _, r := range t.roas[c] {
			covering = append(covering, r)
			if r.ASN == origin && origin != 0 && p.Bits() <= r.MaxLength {
				state = Valid
			} else if state != Valid {
				state = Invalid
			}
		}
	}
	return state, covering
}

// ASPAs is how many networks have published their providers.
func (v *Validator) ASPAs() int {
	if t := v.cur.Load(); t != nil {
		return len(t.aspas)
	}
	return 0
}

// Path checks an AS path, neighbor first, against what networks publish about
// their providers. Traffic paths go up from customer to provider, across at
// most one peering, and down again. A path that comes down and goes up again
// is a leak. The networks where that can have happened are returned with it: one
// if it is certain, several if too few networks published their providers.
//
// This is the downstream procedure of draft-ietf-sidrops-aspa-verification. It
// is the mildest one, so what it calls invalid is so whatever the neighbor is.
func (v *Validator) Path(asns []uint32) (state State, suspects []uint32) {
	t := v.cur.Load()
	if t == nil || len(t.aspas) == 0 {
		return Unknown, nil
	}
	path := make([]uint32, 0, len(asns)) // Origin first, prepending removed.
	for i := len(asns) - 1; i >= 0; i-- {
		if len(path) == 0 || path[len(path)-1] != asns[i] {
			path = append(path, asns[i])
		}
	}
	n := len(path)
	if n == 0 {
		return Valid, nil
	}
	// How far a run of customer to provider hops can go, and surely goes.
	ramp := func(at func(int) uint32) (most, least int) {
		most, least = n, n
		for i := range n - 1 {
			providers, published := t.aspas[at(i)]
			if published && providers[at(i+1)] {
				continue
			}
			least = min(least, i+1)
			if published {
				return i + 1, least
			}
		}
		return most, least
	}
	maxUp, minUp := ramp(func(i int) uint32 { return path[i] })
	maxDown, minDown := ramp(func(i int) uint32 { return path[n-1-i] })
	switch {
	case maxUp+maxDown < n:
		return Invalid, path[maxUp : n-maxDown]
	case minUp+minDown < n:
		return NotFound, nil
	}
	return Valid, nil
}

// Refresh loads from a file path or HTTPS URL now and then periodically. Old
// data stays in use when a refresh fails.
func (v *Validator) Refresh(ctx context.Context, source string, every time.Duration, log *slog.Logger) {
	fetch.Repeat(ctx, "RPKI data", every, log, func(ctx context.Context) (int, error) {
		err := fetch.Load(ctx, source, v.Load)
		n, _ := v.Status()
		return n, err
	})
}
