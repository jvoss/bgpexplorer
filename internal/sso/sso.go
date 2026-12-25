// Package sso signs people in through an identity provider: with OpenID
// Connect, or behind a proxy that has already done so.
package sso

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// CallbackPath is where the provider sends people back to.
const CallbackPath = "/api/v1/auth/sso/callback"

// Everyone in a list of groups stands for whoever can sign in.
const Everyone = "*"

// Roles maps the groups of a provider to roles, from the environment. Access
// rules, which administrators edit, come on top.
type Roles struct{ Viewers, Operators, Admins []string }

// Match reports whether one of the groups is allowed.
func Match(allowed, groups []string) bool {
	return slices.Contains(allowed, Everyone) || slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(allowed, g) })
}

// For returns the highest role that the groups give, or nothing.
func (r *Roles) For(groups []string) string {
	in := func(allowed []string) bool { return Match(allowed, groups) }
	switch {
	case in(r.Admins):
		return "admin"
	case in(r.Operators):
		return "operator"
	case in(r.Viewers):
		return "viewer"
	}
	return ""
}

// Config describes an OpenID Connect provider.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	PublicURL    string // Where browsers reach this server.
	Label        string // On the sign-in button.
	Scopes       []string
	NameClaim    string
	GroupsClaim  string // Dots reach into objects, as in realm_access.roles.
}

// Check finds mistakes that would otherwise show at the first sign-in.
func (c *Config) Check() error {
	for name, v := range map[string]string{"OIDC_ISSUER": c.Issuer, "PUBLIC_URL": c.PublicURL} {
		u, err := url.Parse(v)
		if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			return fmt.Errorf("BGPX_%s must be a full URL such as https://login.example.net", name)
		}
	}
	if c.ClientID == "" {
		return errors.New("BGPX_OIDC_CLIENT_ID is required")
	}
	return nil
}

// Identity is a person that the provider vouches for.
type Identity struct {
	Subject string // Stable and unique, unlike a name.
	Name    string
	Groups  []string
}

// Reasons to turn somebody away.
var (
	ErrNotAllowed = errors.New("no group of this person has access")
	ErrBadReply   = errors.New("the reply does not belong to a sign-in that started here")
	ErrNoName     = errors.New("the provider sent no usable name")
)

// Provider talks to one identity provider.
type Provider struct {
	cfg  Config
	http *http.Client
	mu   sync.Mutex
	up   *oidc.Provider
}

// New returns a provider. It does not connect yet, so that this server starts
// while the provider is down.
func New(c *Config) *Provider {
	return &Provider{cfg: *c, http: &http.Client{Timeout: 10 * time.Second}}
}

// Label is what the sign-in button says.
func (p *Provider) Label() string { return p.cfg.Label }

func (p *Provider) discover() (*oidc.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.up == nil {
		// The provider keeps this context to fetch new keys later on.
		up, err := oidc.NewProvider(oidc.ClientContext(context.Background(), p.http), p.cfg.Issuer)
		if err != nil {
			return nil, fmt.Errorf("reach the identity provider: %w", err)
		}
		p.up = up
	}
	return p.up, nil
}

func (p *Provider) oauth(up *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret, Endpoint: up.Endpoint(),
		RedirectURL: strings.TrimSuffix(p.cfg.PublicURL, "/") + CallbackPath, Scopes: append([]string{oidc.ScopeOpenID}, p.cfg.Scopes...)}
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // Never fails.
	return base64.RawURLEncoding.EncodeToString(b)
}

// Start returns where to send the browser, and what it has to keep in a cookie
// until it comes back.
func (p *Provider) Start() (to, keep string, err error) {
	up, err := p.discover()
	if err != nil {
		return "", "", err
	}
	state, nonce, verifier := random(), random(), oauth2.GenerateVerifier()
	to = p.oauth(up).AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	return to, strings.Join([]string{state, nonce, verifier}, "."), nil
}

// Finish checks the reply and returns who signed in.
func (p *Provider) Finish(ctx context.Context, keep, state, code string) (Identity, error) {
	kept := strings.Split(keep, ".")
	if len(kept) != 3 || kept[0] == "" || code == "" || subtle.ConstantTimeCompare([]byte(kept[0]), []byte(state)) != 1 {
		return Identity{}, ErrBadReply
	}
	up, err := p.discover()
	if err != nil {
		return Identity{}, err
	}
	ctx = oidc.ClientContext(ctx, p.http)
	oc := p.oauth(up)
	tok, err := oc.Exchange(ctx, code, oauth2.VerifierOption(kept[2]))
	if err != nil {
		return Identity{}, fmt.Errorf("exchange the code: %w", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := up.VerifierContext(ctx, &oidc.Config{ClientID: p.cfg.ClientID}).Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("verify the ID token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(kept[1])) != 1 {
		return Identity{}, ErrBadReply
	}
	claims := map[string]any{}
	if err := id.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("read the ID token: %w", err)
	}
	// Some providers keep groups and names out of the token.
	if up.UserInfoEndpoint() != "" && (find(claims, p.cfg.GroupsClaim) == nil || find(claims, p.cfg.NameClaim) == nil) {
		more, err := up.UserInfo(ctx, oc.TokenSource(ctx, tok))
		if err != nil {
			return Identity{}, fmt.Errorf("ask for user details: %w", err)
		}
		if more.Subject != id.Subject {
			return Identity{}, ErrBadReply
		}
		extra := map[string]any{}
		if err := more.Claims(&extra); err != nil {
			return Identity{}, fmt.Errorf("read user details: %w", err)
		}
		for k, v := range extra {
			if _, ok := claims[k]; !ok {
				claims[k] = v
			}
		}
	}
	return p.identity(id.Issuer+"\n"+id.Subject, claims)
}

func (p *Provider) identity(subject string, claims map[string]any) (Identity, error) {
	name, _ := find(claims, p.cfg.NameClaim).(string)
	if name == "" && claims["email_verified"] != false {
		name, _ = claims["email"].(string)
	}
	name, err := CleanName(name)
	return Identity{Subject: subject, Name: name, Groups: texts(find(claims, p.cfg.GroupsClaim))}, err
}

// find follows a path of names. A claim whose own name has dots wins.
func find(claims map[string]any, path string) any {
	if v, ok := claims[path]; ok {
		return v
	}
	head, rest, more := strings.Cut(path, ".")
	if !more {
		return nil
	}
	inner, _ := claims[head].(map[string]any)
	return find(inner, rest)
}

func texts(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

var namePattern = regexp.MustCompile(`^[a-z0-9._@+-]{1,64}$`)

// CleanName brings a name into the form that accounts have.
func CleanName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !namePattern.MatchString(name) {
		return "", ErrNoName
	}
	return name, nil
}

// Proxy trusts a proxy in front of this server that signs people in, such as
// oauth2-proxy or Authelia.
type Proxy struct {
	UserHeader   string
	GroupsHeader string
	From         []netip.Prefix // Addresses of the proxy itself.
}

// Check finds a mistake that would let anyone in.
func (p *Proxy) Check() error {
	if len(p.From) == 0 {
		return errors.New("BGPX_PROXY_AUTH_FROM must name the addresses of the proxy, or anyone could claim to be anyone")
	}
	return nil
}

// Identify reads the headers of a request that came straight from peer. It
// returns false when the proxy did not name anyone.
func (p *Proxy) Identify(peer netip.Addr, header func(string) string) (Identity, bool, error) {
	if p == nil || !slices.ContainsFunc(p.From, func(x netip.Prefix) bool { return x.Contains(peer.Unmap()) }) {
		return Identity{}, false, nil
	}
	user := header(p.UserHeader)
	if user == "" {
		return Identity{}, false, nil
	}
	name, err := CleanName(user)
	if err != nil {
		return Identity{}, true, err
	}
	var groups []string
	if p.GroupsHeader != "" {
		groups = strings.FieldsFunc(header(p.GroupsHeader), func(r rune) bool { return r == ',' || r == ';' || r == '|' })
		for i := range groups {
			groups[i] = strings.TrimSpace(groups[i])
		}
	}
	return Identity{Subject: name, Name: name, Groups: groups}, true, nil
}
