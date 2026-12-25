// Package rpki validates route origins (RFC 6811) against validated ROA
// payloads exported as JSON by rpki-client, Routinator or OctoRPKI.
package rpki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jvoss/bgpexplorer/internal/rtarget"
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

const maxDownload = 512 << 20

// ROA is one validated payload.
type ROA struct {
	ASN       uint32       `json:"asn"`
	Prefix    netip.Prefix `json:"prefix"`
	MaxLength int          `json:"max_length"`
	TA        string       `json:"trust_anchor,omitempty"`
}

type table struct {
	roas   map[netip.Prefix][]ROA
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
	}
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("decode ROA export: %w", err)
	}
	if len(doc.ROAs) == 0 {
		return errors.New("ROA export is empty")
	}
	t := &table{roas: make(map[netip.Prefix][]ROA, len(doc.ROAs)), loaded: time.Now()}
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

// Refresh loads from a file path or HTTPS URL now and then periodically. Old
// data stays in use when a refresh fails.
func (v *Validator) Refresh(ctx context.Context, source string, every time.Duration, log *slog.Logger) {
	for {
		wait := every
		if err := v.loadFrom(ctx, source); err != nil {
			wait = min(every, time.Minute)
			log.Warn("could not refresh RPKI data", "error", err)
		} else {
			n, _ := v.Status()
			log.Info("loaded RPKI data", "roas", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (v *Validator) loadFrom(ctx context.Context, source string) error {
	if !strings.Contains(source, "://") {
		f, err := os.Open(source) //nolint:gosec // operator-supplied path
		if err != nil {
			return fmt.Errorf("open ROA export: %w", err)
		}
		defer func() { _ = f.Close() }()
		return v.Load(f)
	}
	if !strings.HasPrefix(source, "https://") {
		return errors.New("RPKI source must be a file or an https URL")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, http.NoBody)
	if err != nil {
		return fmt.Errorf("request ROA export: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download ROA export: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download ROA export: status %d", resp.StatusCode)
	}
	return v.Load(io.LimitReader(resp.Body, maxDownload))
}
