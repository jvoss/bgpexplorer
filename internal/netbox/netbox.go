// Package netbox asks a NetBox server, where an organization documents its
// addresses, what an address or prefix is for.
//
// It is a system of the operator, unlike the public databases of package
// sources: private addresses may be asked about, but only inside the ranges
// that an administrator has listed.
package netbox

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// TokenPurpose binds the encrypted token to its use.
const TokenPurpose = "netbox"

// NetBoxAddress is an address as NetBox knows it. The API names its types
// after these, so they say where they come from.
type NetBoxAddress struct { //nolint:revive // see above
	Address     netip.Addr `json:"address"`
	Device      string     `json:"device,omitempty" doc:"Device or virtual machine that has it"`
	Interface   string     `json:"interface,omitempty"`
	Site        string     `json:"site,omitempty"`
	DNSName     string     `json:"dns_name,omitempty"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status,omitempty"`
	Role        string     `json:"role,omitempty"`
	Tenant      string     `json:"tenant,omitempty"`
	VRF         string     `json:"vrf,omitempty"`
	URL         string     `json:"url,omitempty" doc:"Its page in NetBox"`
}

// NetBoxPrefix is a prefix as NetBox knows it.
type NetBoxPrefix struct { //nolint:revive // see NetBoxAddress
	Prefix      netip.Prefix `json:"prefix"`
	Description string       `json:"description,omitempty"`
	Status      string       `json:"status,omitempty"`
	Role        string       `json:"role,omitempty"`
	Site        string       `json:"site,omitempty" doc:"Site, or another place that it belongs to"`
	Tenant      string       `json:"tenant,omitempty"`
	VRF         string       `json:"vrf,omitempty"`
	VLAN        string       `json:"vlan,omitempty"`
	URL         string       `json:"url,omitempty" doc:"Its page in NetBox"`
}

// Errors that people can do something about.
var (
	ErrOff    = errors.New("NetBox is not in use")
	ErrRange  = errors.New("the address is outside of the ranges that NetBox is asked about")
	ErrDenied = errors.New("NetBox refused the token")
)

const (
	remembered = 10 * time.Minute
	failedFor  = 30 * time.Second
	maxCached  = 20000
	maxAnswer  = 8 << 20
	perAsk     = 50 // Addresses in one request, which keeps URLs short.
	atOnce     = 4
	budget     = 15 * time.Second
)

// Settings reads the configuration and opens the encrypted token.
type Settings interface {
	NetBox(ctx context.Context) (metastore.NetBox, error)
}

// Opener decrypts the token.
type Opener interface {
	OpenText(purpose string, sealed []byte) (string, error)
}

// Client asks NetBox and remembers the answers.
type Client struct {
	settings Settings
	box      Opener
	asked    *prometheus.CounterVec
	slots    chan struct{}

	mu      sync.Mutex
	version time.Time // Of the settings that the rest belongs to.
	http    *http.Client
	cache   map[string]entry
}

type entry struct {
	until time.Time
	value any
	err   error
}

// New returns a client.
func New(s Settings, box Opener, reg prometheus.Registerer) *Client {
	c := &Client{settings: s, box: box, slots: make(chan struct{}, atOnce), cache: map[string]entry{},
		asked: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bgpx_netbox_requests_total", Help: "Requests to NetBox, by result."}, []string{"result"})}
	reg.MustRegister(c.asked)
	return c
}

// conn is NetBox with one state of the settings.
type conn struct {
	base   string
	token  string
	ranges []netip.Prefix
	http   *http.Client
}

// HTTPClient returns a client that trusts ca, if it is not empty, besides the
// authorities of the system. Redirects are errors: they could carry the token
// to another host.
func HTTPClient(ca string) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert,errcheck // always this type
	if ca != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			return nil, errors.New("the certificate is not in PEM format")
		}
		t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func (c *Client) open(ctx context.Context) (*conn, error) {
	n, err := c.settings.NetBox(ctx)
	if err != nil {
		return nil, err
	}
	if !n.Enabled {
		return nil, ErrOff
	}
	return c.dial(&n)
}

func (c *Client) dial(n *metastore.NetBox) (*conn, error) {
	token, err := c.box.OpenText(TokenPurpose, n.Token)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.http == nil || !c.version.Equal(n.UpdatedAt) {
		h, err := HTTPClient(n.CA)
		if err != nil {
			return nil, err
		}
		if c.http != nil {
			c.http.CloseIdleConnections()
		}
		c.http, c.version, c.cache = h, n.UpdatedAt, map[string]entry{}
	}
	return &conn{base: n.URL, token: token, ranges: n.Ranges, http: c.http}, nil
}

func (n *conn) covers(p netip.Prefix) bool {
	return slices.ContainsFunc(n.ranges, func(r netip.Prefix) bool { return r.Bits() <= p.Bits() && r.Contains(p.Addr()) })
}

func (n *conn) get(ctx context.Context, path string, q url.Values, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.base+path+"?"+q.Encode(), http.NoBody)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	scheme := "Token "
	if strings.HasPrefix(n.token, "nbt_") { // Tokens since NetBox 4.5.
		scheme = "Bearer "
	}
	req.Header.Set("Authorization", scheme+n.token)
	req.Header.Set("Accept", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("reach NetBox: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrDenied
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return errors.New("NetBox redirects elsewhere; enter the address it redirects to")
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("NetBox answered with status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(into); err != nil {
		return fmt.Errorf("read the answer of NetBox: %w", err)
	}
	return nil
}

type (
	named struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Display string `json:"display"`
	}
	label struct {
		Label string `json:"label"`
	}
	addressRow struct {
		ID          int64  `json:"id"`
		Address     string `json:"address"`
		DNSName     string `json:"dns_name"`
		Description string `json:"description"`
		Status      *label `json:"status"`
		Role        *label `json:"role"`
		Tenant      *named `json:"tenant"`
		VRF         *named `json:"vrf"`
		Object      *struct {
			Name    string `json:"name"`
			Device  *named `json:"device"`
			Machine *named `json:"virtual_machine"`
		} `json:"assigned_object"`
	}
	prefixRow struct {
		ID          int64        `json:"id"`
		Prefix      netip.Prefix `json:"prefix"`
		Description string       `json:"description"`
		Status      *label       `json:"status"`
		Role        *named       `json:"role"`
		Tenant      *named       `json:"tenant"`
		VRF         *named       `json:"vrf"`
		VLAN        *named       `json:"vlan"`
		Scope       *named       `json:"scope"` // Since NetBox 4.2.
		Site        *named       `json:"site"`  // Before.
	}
	page[T any] struct {
		Results []T `json:"results"`
	}
)

func (n *named) text() string {
	switch {
	case n == nil:
		return ""
	case n.Name != "":
		return n.Name
	}
	return n.Display
}

func (l *label) text() string {
	if l == nil {
		return ""
	}
	return l.Label
}

// Addresses returns what is known about addresses. Those outside of the ranges
// and unknown ones are missing.
func (c *Client) Addresses(ctx context.Context, addrs []netip.Addr) ([]NetBoxAddress, error) {
	n, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	out := []NetBoxAddress{}
	var missing []netip.Addr
	seen := map[netip.Addr]bool{}
	var failed error
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		if !a.IsValid() || seen[a] || !n.covers(netip.PrefixFrom(a, a.BitLen())) {
			continue
		}
		seen[a] = true
		switch e, ok := c.recall("a " + a.String()); {
		case !ok:
			missing = append(missing, a)
		case e.err != nil:
			failed = e.err
		default:
			out = append(out, e.value.([]NetBoxAddress)...) //nolint:forcetypeassert,errcheck // stored below
		}
	}
	for part := range slices.Chunk(missing, perAsk) {
		found, err := c.addresses(ctx, n, part)
		if err != nil {
			failed = err
		}
		byAddr := map[netip.Addr][]NetBoxAddress{}
		for i := range found {
			byAddr[found[i].Address] = append(byAddr[found[i].Address], found[i])
		}
		for _, a := range part {
			c.remember("a "+a.String(), byAddr[a], err)
		}
		out = append(out, found...)
	}
	return out, failed
}

func (c *Client) addresses(ctx context.Context, n *conn, part []netip.Addr) ([]NetBoxAddress, error) {
	q := url.Values{"limit": {"1000"}}
	for _, a := range part {
		q.Add("address", a.String())
	}
	var got page[addressRow]
	if err := c.ask(ctx, n, "/api/ipam/ip-addresses/", q, &got); err != nil {
		return nil, err
	}
	out := make([]NetBoxAddress, 0, len(got.Results))
	devices := map[int64][]int{}
	for i := range got.Results {
		r := &got.Results[i]
		p, err := netip.ParsePrefix(r.Address)
		if err != nil || !slices.Contains(part, p.Addr()) {
			continue
		}
		x := NetBoxAddress{Address: p.Addr(), DNSName: r.DNSName, Description: r.Description, Status: r.Status.text(), Role: r.Role.text(),
			Tenant: r.Tenant.text(), VRF: r.VRF.text(), URL: n.base + "/ipam/ip-addresses/" + strconv.FormatInt(r.ID, 10) + "/"}
		if o := r.Object; o != nil {
			x.Interface = o.Name
			if x.Device = o.Machine.text(); o.Device != nil {
				x.Device = o.Device.text()
				devices[o.Device.ID] = append(devices[o.Device.ID], len(out))
			}
		}
		out = append(out, x)
	}
	if len(devices) == 0 {
		return out, nil
	}
	// The site belongs to the device. It is a bonus, so a token that may not
	// read devices still gives the rest.
	q = url.Values{"limit": {"1000"}}
	for id := range devices {
		q.Add("id", strconv.FormatInt(id, 10))
	}
	var ds page[struct {
		ID   int64  `json:"id"`
		Site *named `json:"site"`
	}]
	if err := c.ask(ctx, n, "/api/dcim/devices/", q, &ds); err != nil {
		return out, nil //nolint:nilerr // see above
	}
	for _, d := range ds.Results {
		for _, i := range devices[d.ID] {
			out[i].Site = d.Site.text()
		}
	}
	return out, nil
}

// Prefixes returns the entries that contain a prefix, the most specific first.
func (c *Client) Prefixes(ctx context.Context, p netip.Prefix) ([]NetBoxPrefix, error) {
	n, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	if p.Addr().Is4In6() {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	if p = p.Masked(); !p.IsValid() || !n.covers(p) {
		return nil, ErrRange
	}
	key := "p " + p.String()
	if e, ok := c.recall(key); ok {
		v, _ := e.value.([]NetBoxPrefix)
		return v, e.err
	}
	var got page[prefixRow]
	err = c.ask(ctx, n, "/api/ipam/prefixes/", url.Values{"contains": {p.String()}, "limit": {"200"}}, &got)
	out := make([]NetBoxPrefix, 0, len(got.Results))
	for i := range got.Results {
		r := &got.Results[i]
		x := NetBoxPrefix{Prefix: r.Prefix, Description: r.Description, Status: r.Status.text(), Role: r.Role.text(), Site: r.Scope.text(), Tenant: r.Tenant.text(),
			VRF: r.VRF.text(), VLAN: r.VLAN.text(), URL: n.base + "/ipam/prefixes/" + strconv.FormatInt(r.ID, 10) + "/"}
		if x.Site == "" {
			x.Site = r.Site.text()
		}
		out = append(out, x)
	}
	slices.SortStableFunc(out, func(a, b NetBoxPrefix) int { return b.Prefix.Bits() - a.Prefix.Bits() })
	c.remember(key, out, err)
	return out, err
}

// Test tries settings before they are saved. It returns the version of NetBox.
func Test(ctx context.Context, base, token, ca string) (string, error) {
	h, err := HTTPClient(ca)
	if err != nil {
		return "", err
	}
	defer h.CloseIdleConnections()
	n := &conn{base: base, token: token, http: h}
	var st struct {
		Version string `json:"netbox-version"`
	}
	if err := n.get(ctx, "/api/status/", nil, &st); err != nil {
		return "", err
	}
	// The status can be open to everybody, so what matters is tried as well.
	for _, path := range []string{"/api/ipam/ip-addresses/", "/api/ipam/prefixes/"} {
		if err := n.get(ctx, path, url.Values{"limit": {"1"}}, &struct{}{}); err != nil {
			return "", err
		}
	}
	return st.Version, nil
}

func (c *Client) ask(ctx context.Context, n *conn, path string, q url.Values, into any) error {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return fmt.Errorf("wait for NetBox: %w", ctx.Err())
	}
	err := n.get(ctx, path, q, into)
	result := "answered"
	if err != nil {
		result = "failed"
	}
	c.asked.WithLabelValues(result).Inc()
	return err
}

func (c *Client) recall(key string) (entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[key]
	return e, ok && time.Now().Before(e.until)
}

func (c *Client) remember(key string, value any, err error) {
	if errors.Is(err, context.Canceled) {
		return // Whoever asked has left. That says nothing about NetBox.
	}
	keep := remembered
	if err != nil {
		keep = failedFor
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= maxCached {
		clear(c.cache)
	}
	c.cache[key] = entry{until: time.Now().Add(keep), value: value, err: err}
}
