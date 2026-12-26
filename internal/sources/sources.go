// Package sources asks public databases outside of this system about prefixes
// and AS numbers.
//
// To add a source, implement Source together with PrefixSource, ASSource or
// both, and list it in Builtin. Switches, the policy on what may be asked,
// caching, limits, metrics and the web interface then work without further code.
package sources

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jvoss/bgpexplorer/internal/asnames"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// SourceInfo describes a source to people.
type SourceInfo struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	About string `json:"about" doc:"What it knows"`
	Host  string `json:"host" doc:"Where questions go"`
}

// Source is a public database.
type Source interface{ Info() SourceInfo }

// PrefixSource knows about prefixes.
type PrefixSource interface {
	Source
	LookupPrefix(ctx context.Context, p netip.Prefix) (*PublicPrefix, error)
}

// ASSource knows about networks.
type ASSource interface {
	Source
	LookupAS(ctx context.Context, asn uint32) (*PublicAS, error)
}

// NetworkSource knows what networks announce.
type NetworkSource interface {
	Source
	LookupNetwork(ctx context.Context, asn uint32) ([]Announced, error)
}

// PublicOrigin is an AS that announces a prefix.
type PublicOrigin struct {
	ASN    uint32       `json:"asn"`
	Prefix netip.Prefix `json:"prefix,omitzero"`
}

// PublicPath is the route of one vantage point.
type PublicPath struct {
	Collector string `json:"collector"`
	Location  string `json:"location,omitempty"`
	Peer      string `json:"peer"`
	ASPath    string `json:"as_path"`
}

// PublicPrefix is what a source knows about a prefix. Sources fill in what they have.
type PublicPrefix struct {
	Prefix       netip.Prefix     `json:"prefix" doc:"What was found, which can be less specific than what was asked"`
	Routing      bool             `json:"routing" doc:"Whether the source watches routes, so that a lack of origins means something"`
	Origins      []PublicOrigin   `json:"origins"`
	Seeing       int              `json:"seeing" doc:"Vantage points that see it"`
	Total        int              `json:"total" doc:"Vantage points that could see it"`
	MoreSpecific []PublicOrigin   `json:"more_specific"`
	Paths        []PublicPath     `json:"paths" doc:"A sample from all collectors, one for each different path"`
	Direct       int              `json:"direct" doc:"Vantage points that hear it from the origin itself"`
	Upstreams    []PublicUpstream `json:"upstreams" doc:"Networks right before the origin, over all vantage points, most seen first"`
	Lengths      []PublicLength   `json:"lengths" doc:"How long the AS paths are, over all vantage points"`
	FirstSeen    *time.Time       `json:"first_seen,omitempty"`
	Facts        []PublicFact     `json:"facts"`
}

// PublicAS is what a source knows about a network.
type PublicAS struct {
	Name  string       `json:"name"`
	Facts []PublicFact `json:"facts"`
}

// PublicFact is anything else worth showing.
type PublicFact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Outcomes of a lookup.
const (
	Answered = "answered"
	Unknown  = "unknown"
	Refused  = "refused"
	Failed   = "failed"
)

// SourceAnswer is the outcome of one source.
type SourceAnswer struct {
	Source  string        `json:"source"`
	Title   string        `json:"title"`
	State   string        `json:"state" enum:"answered,unknown,refused,failed" doc:"refused means that the policy kept the question inside"`
	Problem string        `json:"problem,omitempty"`
	Prefix  *PublicPrefix `json:"prefix,omitempty"`
	AS      *PublicAS     `json:"as,omitempty"`
	Network []Announced   `json:"-"`
}

// Announced is a prefix that a network announced lately.
type Announced struct {
	Prefix netip.Prefix
	Last   time.Time // When it was last seen.
}

// ErrUnknown says that a source answered but has nothing.
var ErrUnknown = errors.New("not known")

// Builtin lists the sources that ship with the system.
func Builtin() []Source {
	c := &Client{HTTP: &http.Client{Timeout: 20 * time.Second, CheckRedirect: redirect}}
	return []Source{
		&RIPEstat{Client: c, Base: "https://stat.ripe.net"}, &RouteViews{Client: c, Base: "https://api.routeviews.org"},
		&RISLive{URL: "wss://ris-live.ripe.net/v1/ws/"}, &RDAP{Client: c, Base: "https://rdap.org"}, &PeeringDB{Client: c, Base: "https://www.peeringdb.com"},
		&IRRExplorer{Client: c, Base: "https://irrexplorer.nlnog.net"},
	}
}

// Registries answer through redirects. They must stay encrypted and may not
// lead to an address.
func redirect(r *http.Request, via []*http.Request) error {
	_, err := netip.ParseAddr(r.URL.Hostname())
	if len(via) > 4 || r.URL.Scheme != "https" || err == nil {
		return errors.New("unexpected redirect")
	}
	return nil
}

const maxAnswer = 16 << 20

// Client fetches JSON.
type Client struct{ HTTP *http.Client }

func (c *Client) get(ctx context.Context, url string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Accept", "application/json, application/rdap+json")
	req.Header.Set("User-Agent", "looking-glass")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("ask: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return ErrUnknown
	case http.StatusTooManyRequests:
		return errors.New("the source asks to slow down")
	default:
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(into); err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	return nil
}

const (
	remembered   = 5 * time.Minute
	failedFor    = 30 * time.Second
	maxCached    = 5000
	atOnce       = 4 // Per source, across everybody who asks here.
	lookupBudget = 25 * time.Second
)

// Policies says what may be asked now.
type Policies interface {
	LookupPolicy(ctx context.Context) (metastore.LookupPolicy, error)
}

// Set asks all sources that are on.
type Set struct {
	meetMu   sync.Mutex
	meetings map[uint32]meeting

	all    []Source
	policy Policies
	slots  map[string]chan struct{}
	asked  *prometheus.CounterVec

	mu    sync.Mutex
	cache map[string]*entry
}

type entry struct {
	ready chan struct{}
	until time.Time
	a     SourceAnswer
}

// NewSet returns a set of sources.
func NewSet(all []Source, p Policies, reg prometheus.Registerer) *Set {
	s := &Set{all: all, policy: p, slots: map[string]chan struct{}{}, cache: map[string]*entry{}, meetings: map[uint32]meeting{},
		asked: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bgpx_outside_lookups_total", Help: "Questions to sources outside, by source and result."}, []string{"source", "result"})}
	for _, x := range all {
		s.slots[x.Info().Name] = make(chan struct{}, atOnce)
	}
	reg.MustRegister(s.asked)
	return s
}

// Sources lists what there is.
func (s *Set) Sources() []SourceInfo {
	out := make([]SourceInfo, len(s.all))
	for i, x := range s.all {
		out[i] = x.Info()
	}
	return out
}

// Known reports whether a source exists.
func (s *Set) Known(name string) bool {
	return slices.ContainsFunc(s.all, func(x Source) bool { return x.Info().Name == name })
}

// notPublic are the special-purpose ranges of RFC 6890 and its successors.
var notPublic = func() (out []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// Outside of 2000::/3 nothing is public yet, and these parts of it are not either.
var (
	global6    = netip.MustParsePrefix("2000::/3")
	notPublic6 = []netip.Prefix{netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20")}
)

// Public reports whether every address of a prefix is a public one.
func Public(p netip.Prefix) bool {
	if !p.IsValid() || p.Addr().Is4In6() {
		return false
	}
	list := notPublic
	if p.Addr().Is6() {
		if p.Bits() < global6.Bits() || !global6.Contains(p.Addr()) {
			return false
		}
		list = notPublic6
	}
	return !slices.ContainsFunc(list, p.Overlaps)
}

func within(p netip.Prefix, ranges []netip.Prefix) bool {
	return slices.ContainsFunc(ranges, func(r netip.Prefix) bool { return r.Bits() <= p.Bits() && r.Contains(p.Addr()) })
}

// plain writes an IPv4 prefix in IPv6 notation as what it is, so that no
// notation leads around the policy. What cannot be read becomes invalid.
func plain(p netip.Prefix) netip.Prefix {
	if p.Addr().Is4In6() {
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	return p.Masked()
}

// refuse says why a question must stay inside, or nothing.
func refuse(l *metastore.LookupPolicy, p netip.Prefix) string {
	switch {
	case !p.IsValid() || p.Addr().Is4In6():
		return "It is not an address or prefix."
	case !l.AllowPrivate && !Public(p):
		return "It is not public address space."
	case len(l.Ranges) > 0 && !within(p, l.Ranges):
		return "It is outside of the ranges that may be looked up."
	}
	return ""
}

// coarse hides host routes and other detail that public tables do not have.
func coarse(p netip.Prefix) netip.Prefix {
	if !p.IsValid() {
		return p
	}
	bits := 24
	if p.Addr().Is6() {
		bits = 48
	}
	return netip.PrefixFrom(p.Addr(), min(p.Bits(), bits)).Masked()
}

// Prefix asks every source that is on. The policy is checked on what was asked
// as well as on what would be sent.
func (s *Set) Prefix(ctx context.Context, p netip.Prefix) ([]SourceAnswer, error) {
	p = plain(p)
	send := coarse(p)
	return s.each(ctx, func(l *metastore.LookupPolicy, x Source) (string, string, func(context.Context, *SourceAnswer) error) {
		from, ok := x.(PrefixSource)
		if !ok {
			return "", "", nil
		}
		why := refuse(l, p)
		if why == "" {
			why = refuse(l, send)
		}
		return send.String(), why, func(ctx context.Context, a *SourceAnswer) (err error) {
			a.Prefix, err = from.LookupPrefix(ctx, send)
			return err
		}
	})
}

// AS asks every source that is on.
func (s *Set) AS(ctx context.Context, asn uint32) ([]SourceAnswer, error) {
	return s.each(ctx, func(l *metastore.LookupPolicy, x Source) (string, string, func(context.Context, *SourceAnswer) error) {
		from, ok := x.(ASSource)
		if !ok {
			return "", "", nil
		}
		return fmt.Sprintf("AS%d", asn), refuseAS(l, asn), func(ctx context.Context, a *SourceAnswer) (err error) {
			a.AS, err = from.LookupAS(ctx, asn)
			return err
		}
	})
}

// Network asks what a network announces, of every source that knows.
func (s *Set) Network(ctx context.Context, asn uint32) ([]SourceAnswer, error) {
	return s.each(ctx, func(l *metastore.LookupPolicy, x Source) (string, string, func(context.Context, *SourceAnswer) error) {
		from, ok := x.(NetworkSource)
		if !ok {
			return "", "", nil
		}
		return fmt.Sprintf("prefixes of AS%d", asn), refuseAS(l, asn), func(ctx context.Context, a *SourceAnswer) (err error) {
			a.Network, err = from.LookupNetwork(ctx, asn)
			return err
		}
	})
}

func refuseAS(l *metastore.LookupPolicy, asn uint32) string {
	if !l.AllowPrivate && asnames.Reserved(asn) != "" {
		return "It is a private or reserved AS number."
	}
	return ""
}

// Followed is what a live feed is asked for.
type Followed struct {
	Prefixes []netip.Prefix // With everything inside them.
	Networks []uint32       // Whatever they announce. Nobody can tell their withdrawals.
}

// Outermost leaves out prefixes that lie inside another one of the list, and
// sorts the rest.
func Outermost(ps []netip.Prefix) []netip.Prefix {
	ps = slices.Clone(ps)
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	out := ps[:0]
	for _, p := range ps { // What contains p sorts before it, with nothing foreign between.
		if len(out) == 0 || !within(p, out[len(out)-1:]) {
			out = append(out, p)
		}
	}
	return out
}

// Feed returns the live source if one is on, and what of it it may be asked
// about. Without one, that is nothing.
func (s *Set) Feed(ctx context.Context, want Followed) (Feed, Followed, error) {
	l, err := s.policy.LookupPolicy(ctx)
	if err != nil {
		return nil, Followed{}, err
	}
	for _, x := range s.all {
		f, ok := x.(Feed)
		if !ok || !slices.Contains(l.Enabled, x.Info().Name) {
			continue
		}
		out := Followed{}
		for _, p := range want.Prefixes {
			p = plain(p)
			if refuse(&l, p) == "" {
				out.Prefixes = append(out.Prefixes, p)
			}
		}
		for _, n := range want.Networks {
			if refuseAS(&l, n) == "" {
				out.Networks = append(out.Networks, n)
			}
		}
		return f, out, nil
	}
	return nil, Followed{}, nil
}

// Following reports whether a live feed covers all of the prefixes.
func (s *Set) Following(ctx context.Context, prefixes []netip.Prefix) bool {
	_, ok, err := s.Feed(ctx, Followed{Prefixes: prefixes})
	return err == nil && len(ok.Prefixes) == len(prefixes)
}

type question func(l *metastore.LookupPolicy, x Source) (key, refused string, ask func(context.Context, *SourceAnswer) error)

func (s *Set) each(ctx context.Context, q question) ([]SourceAnswer, error) {
	l, err := s.policy.LookupPolicy(ctx)
	if err != nil {
		return nil, err
	}
	answers := make([]*SourceAnswer, len(s.all))
	var wg sync.WaitGroup
	for i, x := range s.all {
		info := x.Info()
		if !slices.Contains(l.Enabled, info.Name) {
			continue
		}
		key, refused, ask := q(&l, x)
		if ask == nil {
			continue
		}
		answers[i] = &SourceAnswer{Source: info.Name, Title: info.Title}
		if refused != "" {
			answers[i].State, answers[i].Problem = Refused, refused
			continue
		}
		wg.Go(func() { *answers[i] = s.once(ctx, key, *answers[i], ask) })
	}
	wg.Wait()
	out := []SourceAnswer{}
	for _, a := range answers {
		if a != nil {
			out = append(out, *a)
		}
	}
	return out, nil
}

// once asks a question once for everybody who has it, and remembers the answer.
func (s *Set) once(ctx context.Context, key string, a SourceAnswer, ask func(context.Context, *SourceAnswer) error) SourceAnswer {
	key = a.Source + " " + key
	now := time.Now()
	s.mu.Lock()
	e := s.cache[key]
	if e == nil || (!e.until.IsZero() && now.After(e.until)) {
		if len(s.cache) >= maxCached {
			s.forget(now)
		}
		e = &entry{ready: make(chan struct{}), a: a}
		s.cache[key] = e
		// Whoever asked first may leave. The others still want to know.
		go s.fill(context.WithoutCancel(ctx), e, ask)
	}
	s.mu.Unlock()
	select {
	case <-e.ready:
		return e.a
	case <-ctx.Done():
		a.State, a.Problem = Failed, "It took too long."
		return a
	}
}

func (s *Set) forget(now time.Time) {
	for k, e := range s.cache {
		if !e.until.IsZero() && now.After(e.until) {
			delete(s.cache, k)
		}
	}
	for k, e := range s.cache {
		if len(s.cache) < maxCached {
			return
		}
		if !e.until.IsZero() {
			delete(s.cache, k)
		}
	}
}

func (s *Set) fill(ctx context.Context, e *entry, ask func(context.Context, *SourceAnswer) error) {
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	a := e.a
	err := func() (err error) {
		defer func() { // A source that sends nonsense must not take the server down.
			if r := recover(); r != nil {
				err = fmt.Errorf("unexpected answer: %v", r)
			}
		}()
		select {
		case s.slots[a.Source] <- struct{}{}:
			defer func() { <-s.slots[a.Source] }()
		case <-ctx.Done():
			return ctx.Err()
		}
		return ask(ctx, &a)
	}()
	keep := remembered
	switch {
	case err == nil:
		a.State = Answered
	case errors.Is(err, ErrUnknown):
		a.State, a.Prefix, a.AS = Unknown, nil, nil
	default:
		a.State, a.Problem, a.Prefix, a.AS, keep = Failed, "The source did not give a usable answer.", nil, nil, failedFor
	}
	s.asked.WithLabelValues(a.Source, a.State).Inc()
	s.mu.Lock()
	e.a, e.until = a, time.Now().Add(keep)
	s.mu.Unlock()
	close(e.ready)
}
