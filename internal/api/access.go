package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/search"
	"github.com/jvoss/bgpexplorer/internal/sso"
)

// limitedOps are the only operations open to guests and limited accounts. Each
// value names what their access rule must allow besides.
//
// An operation belongs here only if every route it returns went through a
// filter that confine has seen. What names something else has to look at the
// scope itself.
var limitedOps = map[string]func(*metastore.AccessRule) bool{
	"me":                  always,
	"logout":              always,
	"as-names":            always,
	"suggest":             always, // See suggestLimited.
	streamID:              always, // See Subscriber.Limit.
	"router-views":        always,
	"router-view":         always,
	"compare-routers":     always,
	"search-destinations": func(r *metastore.AccessRule) bool { return r.Search },
	"count-routes":        func(r *metastore.AccessRule) bool { return r.Search },
	"route-history":       func(r *metastore.AccessRule) bool { return r.History },
	"communities":         func(r *metastore.AccessRule) bool { return r.Communities },
	"own-keys":            signedIn,
	"create-own-key":      signedIn,
	"revoke-own-key":      signedIn,
}

func always(*metastore.AccessRule) bool     { return true }
func signedIn(r *metastore.AccessRule) bool { return !r.Guests }

const (
	maxGuests       = 16 // Requests of all guests together, so that they cannot crowd out accounts.
	maxGuestStreams = 500
)

// scope is what a caller without a full role may see.
type scope struct {
	rule *metastore.AccessRule
	vrfs []metastore.VRF
	open []metastore.PublicTable // VRFs that routers report and that guests may see.
}

func scoped(ctx context.Context) *scope {
	v, _ := ctx.Value(scopeKey).(*scope)
	return v
}

// rate reports whether the caller may know how much changes in the open tables.
// Who sees only some addresses must not learn about the others.
func (v *scope) rate() bool { return v.rule.Global && len(v.rule.Ranges) == 0 }

func (v *scope) names() []string {
	out := make([]string, 0, len(v.vrfs)+len(v.open))
	for i := range v.vrfs {
		out = append(out, v.vrfs[i].Name)
	}
	for i := range v.open {
		if !slices.ContainsFunc(out, func(n string) bool { return strings.EqualFold(n, v.open[i].Name) }) {
			out = append(out, v.open[i].Name)
		}
	}
	return out
}

func (v *scope) vrf(name string) *metastore.VRF {
	for i := range v.vrfs {
		if strings.EqualFold(v.vrfs[i].Name, name) {
			return &v.vrfs[i]
		}
	}
	return nil
}

// permits reports whether a limited caller may use the operation this way.
func (v *scope) permits(c huma.Context) bool {
	allowed, ok := limitedOps[c.Operation().OperationID]
	return ok && allowed(v.rule) && (v.rule.History || c.Query("at") == "")
}

// operations lists what a limited caller may use.
func (v *scope) operations() []string {
	ids := []string{}
	for id, allowed := range limitedOps {
		if allowed(v.rule) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// decide finds the role that groups give, from the environment and the rules.
// The rule is set only for limited access. No role means no access.
func decide(env *sso.Roles, rules []metastore.AccessRule, groups []string) (auth.Role, *metastore.AccessRule) {
	best := auth.Role(env.For(groups))
	var limited *metastore.AccessRule
	for i := range rules {
		r := &rules[i]
		if !r.Enabled || r.Guests || !sso.Match(r.Groups, groups) {
			continue
		}
		switch role := auth.Role(r.Role); {
		case role != auth.Limited:
			if best == "" || role.Allows(best) {
				best = role
			}
		case limited == nil:
			limited = r
		}
	}
	if best == "" && limited != nil {
		return auth.Limited, limited
	}
	return best, nil
}

// settle works out what a caller may do whose access rules decide: guests, and
// people of an identity provider. Rules are read for each request, so that a
// change counts at once.
func (s *Server) settle(ctx context.Context, p auth.Principal) (auth.Principal, *scope, error) {
	rules, err := s.meta.AccessRules(ctx)
	if err != nil {
		return p, nil, err
	}
	var rule *metastore.AccessRule
	var open []metastore.PublicTable
	if p.Via == "guest" {
		for i := range rules {
			if rules[i].Guests && rules[i].Enabled {
				rule = &rules[i]
			}
		}
		if rule == nil {
			return p, nil, metastore.ErrNotFound
		}
		if open, err = s.meta.PublicTables(ctx); err != nil {
			return p, nil, err
		}
	} else if p.Role, rule = decide(&s.cfg.Roles, rules, p.Groups); p.Role == "" {
		return p, nil, metastore.ErrNotFound
	}
	if rule == nil {
		return p.Capped(), nil, nil
	}
	v := &scope{rule: rule, open: open}
	if len(rule.VRFs) > 0 {
		if v.vrfs, err = s.meta.VRFsByID(ctx, rule.VRFs); err != nil {
			return p, nil, err
		}
	}
	return p, v, nil
}

// catalog resolves names in searches. Limited callers learn only of VRFs that
// they may see.
func (s *Server) catalog(ctx context.Context) search.Lookup {
	l := search.Catalog(ctx, s.meta)
	if v := scoped(ctx); v != nil {
		l.VRF = func(name string) (routestore.VRF, error) {
			x := v.find(name)
			if x == nil {
				return routestore.VRF{}, search.ErrUnknownVRF
			}
			return *x, nil
		}
		l.Reported = nil
	}
	return l
}

// find returns what a name stands for, among what a limited caller may see.
func (v *scope) find(name string) *routestore.VRF {
	var out routestore.VRF
	x := v.vrf(name)
	if x != nil {
		out.Targets = x.Import
	}
	for i := range v.open {
		if strings.EqualFold(v.open[i].Name, name) {
			out.Tables = append(out.Tables, routestore.Table(v.open[i].Table))
		}
	}
	if x == nil && len(out.Tables) == 0 {
		return nil
	}
	return &out
}

// confine keeps a limited caller to what the access rule opens.
func confine(ctx context.Context, f *routestore.Filter) {
	v := scoped(ctx)
	if v == nil {
		return
	}
	f.Scope = &routestore.Scope{Global: v.rule.Global, Private: v.rule.Private, Within: v.rule.Ranges}
	for i := range v.vrfs {
		f.Scope.Targets = append(f.Scope.Targets, v.vrfs[i].Import...)
	}
	for i := range v.open {
		f.Scope.Tables = append(f.Scope.Tables, routestore.Table(v.open[i].Table))
	}
}

// mayLookUp explains a refusal, where a filter alone would find nothing.
func mayLookUp(f *routestore.Filter, vrf string) error {
	switch {
	case f.Scope == nil || vrf != "":
	case f.Prefix.IsValid() && !f.Scope.Allows(f.Prefix):
		return huma.Error403Forbidden("Your access does not include this address.")
	case !f.Scope.Global && len(f.Scope.Tables) == 0 && !slices.ContainsFunc(f.Families, func(x string) bool { return slices.Contains(vpnTables, x) || x == "l2vpn-vpls" }):
		return huma.Error403Forbidden("Your access does not include the global table.")
	}
	return nil
}

func (s *Server) registerAccess(api huma.API, mux *http.ServeMux) {
	type options struct {
		Password bool   `json:"password" doc:"Whether accounts with a password can sign in"`
		SSO      string `json:"sso,omitempty" doc:"Name of the identity provider, when there is one"`
		Public   bool   `json:"public" doc:"Whether some pages open without signing in"`
	}
	add(api, public, http.MethodGet, "/auth/options", "auth-options", "Ways to sign in", "Account", func(ctx context.Context, _ *empty) (*out[options], error) {
		in, err := s.signIn(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		o := options{Password: in.Passwords}
		if s.cfg.SSO != nil {
			o.SSO = s.cfg.SSO.Label()
		}
		rules, err := s.meta.AccessRules(ctx)
		o.Public = slices.ContainsFunc(rules, func(r metastore.AccessRule) bool { return r.Guests && r.Enabled })
		return &out[options]{o}, s.failure(ctx, err)
	})
	const tag = "Administration"
	add(api, auth.Admin, http.MethodGet, "/access-rules", "access-rules", "What guests and groups may do", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.AccessRule]], error) {
		rs, err := s.meta.AccessRules(ctx)
		return items(rs), s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPost, "/access-rules", "create-access-rule", "Open something to guests or groups", tag, func(ctx context.Context, in *accessIn) (*out[metastore.AccessRule], error) {
		return s.saveAccess(ctx, 0, &in.Body)
	})
	add(api, auth.Admin, http.MethodPut, "/access-rules/{id}", "update-access-rule", "Change an access rule", tag, func(ctx context.Context, in *struct {
		IDInput
		accessIn
	}) (*out[metastore.AccessRule], error) {
		return s.saveAccess(ctx, in.ID, &in.Body)
	})
	add(api, auth.Admin, http.MethodDelete, "/access-rules/{id}", "delete-access-rule", "Delete an access rule", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		return s.deleted(ctx, "access-rule.delete", in.ID, s.meta.DeleteAccessRule(ctx, in.ID))
	})
	// Browsers navigate to these, so they answer with redirects.
	mux.HandleFunc("GET /api/v1/auth/sso/start", s.startSSO)
	mux.HandleFunc("GET "+sso.CallbackPath, s.finishSSO)
}

// AccessRuleInput is what an administrator sets.
type AccessRuleInput struct {
	Name        string         `json:"name" minLength:"1" maxLength:"100"`
	Enabled     bool           `json:"enabled"`
	Guests      bool           `json:"guests" doc:"Applies to whoever did not sign in. There can be one such rule"`
	Groups      []string       `json:"groups" maxItems:"100" doc:"Groups of the identity provider. * means everyone who signs in there"`
	Role        string         `json:"role" enum:"limited,viewer,operator,admin"`
	Global      bool           `json:"global" doc:"See the global table"`
	Private     bool           `json:"private" doc:"Also see private and reserved addresses in the global table"`
	Ranges      []netip.Prefix `json:"ranges" maxItems:"200" doc:"See only these ranges of the global table. Empty means all"`
	VRFs        []int64        `json:"vrfs" maxItems:"200" doc:"See the routes that these VRFs import"`
	Search      bool           `json:"search" doc:"Search and browse, not only look up one address"`
	History     bool           `json:"history" doc:"See changes, and routes at a past time"`
	Communities bool           `json:"communities,omitempty" doc:"See what communities mean, in the words of your own list"`
}

type accessIn struct{ Body AccessRuleInput }

func (s *Server) saveAccess(ctx context.Context, id int64, in *AccessRuleInput) (*out[metastore.AccessRule], error) {
	r := metastore.AccessRule{ID: id, Name: strings.TrimSpace(in.Name), Enabled: in.Enabled, Guests: in.Guests, Role: in.Role, UpdatedBy: caller(ctx).Name}
	for _, g := range in.Groups {
		if g = strings.TrimSpace(g); g != "" {
			r.Groups = append(r.Groups, g)
		}
	}
	switch {
	case r.Name == "":
		return nil, huma.Error422UnprocessableEntity("Give the rule a name.")
	case r.Guests && (r.Role != string(auth.Limited) || len(r.Groups) > 0):
		return nil, huma.Error422UnprocessableEntity("Guests can only get limited access, in a rule of their own.")
	case !r.Guests && len(r.Groups) == 0:
		return nil, huma.Error422UnprocessableEntity("Name at least one group, or let the rule apply to guests.")
	}
	if r.Role == string(auth.Limited) {
		if !in.Global && len(in.VRFs) == 0 {
			return nil, huma.Error422UnprocessableEntity("Limited access needs the global table or at least one VRF.")
		}
		r.Global, r.Private, r.VRFs, r.Search, r.History, r.Communities = in.Global, in.Private, in.VRFs, in.Search, in.History, in.Communities
		for _, p := range in.Ranges {
			if !p.IsValid() || p.Addr().Is4In6() {
				return nil, huma.Error422UnprocessableEntity("Every range must be a prefix, for example 198.51.100.0/24.")
			}
			r.Ranges = append(r.Ranges, p.Masked())
		}
	}
	saved, err := s.meta.SaveAccessRule(ctx, &r)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "access-rule.save", saved.Name, map[string]any{"rule": saved})
	return &out[metastore.AccessRule]{saved}, nil
}

const ssoLife = 10 * time.Minute

// ssoCookie holds what ties the reply to the browser that asked. It has to
// come along when the provider sends the browser back, which Strict prevents.
func (s *Server) ssoCookie(value string, maxAge int) *http.Cookie {
	c := s.cookie(value, maxAge) //nolint:gosec // s.cookie sets every attribute
	c.Name += "_sso"
	c.SameSite = http.SameSiteLaxMode
	return &c
}

// back returns to the page. The reason is one of a few words that it knows.
func back(w http.ResponseWriter, r *http.Request, reason string) {
	to := "/"
	if reason != "" {
		to = "/?" + url.Values{"signin": {reason}}.Encode()
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) startSSO(w http.ResponseWriter, r *http.Request) {
	if s.cfg.SSO == nil {
		http.NotFound(w, r)
		return
	}
	if !s.requests.Allow("ip:" + network(r.Context())) {
		back(w, r, "busy")
		return
	}
	to, keep, err := s.cfg.SSO.Start()
	if err != nil {
		s.log.Error("could not start single sign-on", "error", err)
		back(w, r, "unavailable")
		return
	}
	http.SetCookie(w, s.ssoCookie(keep, int(ssoLife/time.Second)))
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) loginSSO(ctx context.Context, id *sso.Identity) (metastore.User, string, error) {
	rules, err := s.meta.AccessRules(ctx)
	if err != nil {
		return metastore.User{}, "", err
	}
	role, _ := decide(&s.cfg.Roles, rules, id.Groups)
	if role == "" {
		return metastore.User{}, "", sso.ErrNotAllowed
	}
	return s.auth.LoginSSO(ctx, id.Subject, id.Name, string(role), id.Groups)
}

func (s *Server) finishSSO(w http.ResponseWriter, r *http.Request) {
	if s.cfg.SSO == nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	if !s.requests.Allow("ip:" + network(ctx)) {
		back(w, r, "busy")
		return
	}
	http.SetCookie(w, s.ssoCookie("", -1)) // It works once.
	keep := ""
	if ck, err := r.Cookie(s.cookieName() + "_sso"); err == nil {
		keep = ck.Value
	}
	id, err := s.cfg.SSO.Finish(ctx, keep, r.URL.Query().Get("state"), r.URL.Query().Get("code"))
	var u metastore.User
	var token string
	if err == nil {
		u, token, err = s.loginSSO(ctx, &id)
	}
	if err != nil {
		reason := "failed"
		switch {
		case errors.Is(err, sso.ErrNotAllowed), errors.Is(err, auth.ErrDenied):
			reason = "denied"
		case errors.Is(err, metastore.ErrConflict):
			reason = "taken"
		}
		s.log.Warn("single sign-on failed", "error", err, "name", id.Name, "groups", id.Groups)
		if err := s.meta.Audit(ctx, id.Name, "login.failed", "sso", address(ctx), nil); err != nil {
			s.log.Error("could not write audit log", "error", err)
		}
		back(w, r, reason)
		return
	}
	if err := s.meta.Audit(ctx, u.Username, "login", "sso", address(ctx), nil); err != nil {
		s.log.Error("could not write audit log", "error", err)
	}
	ck := s.cookie(token, int(auth.SessionLifetime/time.Second))
	http.SetCookie(w, &ck)
	back(w, r, "")
}
