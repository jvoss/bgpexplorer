package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
)

type out[T any] struct {
	Body T
}

type list[T any] struct {
	Items []T `json:"items"`
}

// tally is a list that was prepared, because it takes a look at every route.
type tally[T any] struct {
	Items []T       `json:"items"`
	At    time.Time `json:"counted_at" doc:"When this was counted. Looking up routes is always live"`
}

func tallied[T any](v []T, at time.Time) *out[tally[T]] {
	if v == nil {
		v = []T{}
	}
	return &out[tally[T]]{tally[T]{v, at}}
}

func items[T any](v []T) *out[list[T]] {
	if v == nil {
		v = []T{}
	}
	return &out[list[T]]{list[T]{v}}
}

type empty struct{}

type me struct {
	Name   string    `json:"name"`
	Role   auth.Role `json:"role" enum:"guest,limited,viewer,operator,admin"`
	Via    string    `json:"via" enum:"session,sso,proxy,key,guest" doc:"How the caller was recognized"`
	Limits *Limits   `json:"limits,omitempty" doc:"Set for guests and limited accounts"`
	// Operations keeps the API reference true for them.
	Operations []string `json:"operations,omitempty" doc:"IDs of the operations open to a guest or limited account. Left out for everybody else"`
}

// Limits is what an access rule opens.
type Limits struct {
	Global      bool     `json:"global"`
	VRFs        []string `json:"vrfs"`
	Search      bool     `json:"search"`
	History     bool     `json:"history"`
	Communities bool     `json:"communities" doc:"Sees what communities mean"`
	Rate        bool     `json:"rate" doc:"Learns from the stream how many routes change in the tables that are open"`
}

type sessionOut struct {
	SetCookie http.Cookie `header:"Set-Cookie"`
	Body      me
}

type endOut struct {
	SetCookie http.Cookie `header:"Set-Cookie"`
}

func (s *Server) cookie(value string, maxAge int) http.Cookie {
	return http.Cookie{Name: s.cookieName(), Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: !s.cfg.PlainHTTP, SameSite: http.SameSiteStrictMode} //nolint:gosec // Secure is off only in development
}

func (s *Server) registerAuth(api huma.API) {
	add(api, public, http.MethodPost, "/auth/login", "login", "Sign in", "Account", s.login)
	add(api, auth.Viewer, http.MethodPost, "/auth/logout", "logout", "Sign out", "Account", s.logout)
	add(api, auth.Viewer, http.MethodGet, "/auth/me", "me", "Who is signed in", "Account",
		func(ctx context.Context, _ *empty) (*out[me], error) {
			p := caller(ctx)
			m := me{Name: p.Name, Role: p.Role, Via: p.Via}
			if v := scoped(ctx); v != nil {
				m.Limits = &Limits{Global: v.rule.Global, VRFs: v.names(), Search: v.rule.Search, History: v.rule.History, Communities: v.rule.Communities, Rate: v.rate()}
				m.Operations = v.operations()
			}
			return &out[me]{m}, nil
		})
	add(api, auth.Viewer, http.MethodPut, "/auth/password", "change-password", "Change your password", "Account", s.changePassword)
}

type loginIn struct {
	Body struct {
		Username string `json:"username" minLength:"1" maxLength:"64"`
		Password string `json:"password" minLength:"1" maxLength:"1024"`
	}
}

func (s *Server) login(ctx context.Context, in *loginIn) (*sessionOut, error) {
	if v, err := s.signIn(ctx); err != nil {
		return nil, s.failure(ctx, err)
	} else if !v.Passwords {
		return nil, huma.Error403Forbidden("Signing in with a password is turned off here.")
	}
	name := strings.ToLower(strings.TrimSpace(in.Body.Username))
	// Throttling by address and account together would let a botnet guess one
	// account; by account alone it would let anyone lock it. So the account
	// limit counts per address, and each address has its own limit too.
	pair, ip := "pair:"+network(ctx)+":"+name, "ip:"+network(ctx)
	// An attempt counts before it is checked, or many at once would all pass.
	if !s.logins.Allow(ip) {
		return nil, huma.Error429TooManyRequests("Too many failed attempts. Wait a few minutes and try again.")
	}
	if !s.logins.Allow(pair) {
		s.logins.Return(ip)
		return nil, huma.Error429TooManyRequests("Too many failed attempts. Wait a few minutes and try again.")
	}
	u, token, err := s.auth.Login(ctx, name, in.Body.Password)
	if errors.Is(err, auth.ErrDenied) {
		if err := s.meta.Audit(ctx, name, "login.failed", "", address(ctx), nil); err != nil {
			s.log.Error("could not write audit log", "error", err)
		}
		return nil, huma.Error401Unauthorized("Wrong username or password.")
	}
	s.logins.Return(pair)
	s.logins.Return(ip)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if err := s.meta.Audit(ctx, u.Username, "login", "", address(ctx), nil); err != nil {
		s.log.Error("could not write audit log", "error", err)
	}
	return &sessionOut{SetCookie: s.cookie(token, int(auth.SessionLifetime/time.Second)), Body: me{Name: u.Username, Role: auth.Role(u.Role), Via: "session"}}, nil
}

type cookieIn struct {
	Cookie string `header:"Cookie" hidden:"true"`
}

// Header lets cookieIn stand in for a request when reading the session cookie.
func (c *cookieIn) Header(string) string { return c.Cookie }

func (s *Server) logout(ctx context.Context, in *cookieIn) (*endOut, error) {
	if t := s.token(in); t != "" {
		if err := s.auth.Logout(ctx, t); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	return &endOut{SetCookie: s.cookie("", -1)}, nil
}

type passwordIn struct {
	Body struct {
		Current    string `json:"current_password" minLength:"1" maxLength:"1024"`
		New        string `json:"new_password" minLength:"12" maxLength:"256"`
		RevokeKeys bool   `json:"revoke_keys,omitempty" doc:"Also revoke your API keys. Otherwise they keep working"`
	}
}

func (s *Server) changePassword(ctx context.Context, in *passwordIn) (*endOut, error) {
	p := caller(ctx)
	if p.Via != "session" {
		return nil, huma.Error403Forbidden("This account has no password here.")
	}
	attempt := "password:" + p.Name
	if !s.logins.Allow(attempt) {
		return nil, huma.Error429TooManyRequests("Too many failed attempts. Wait a few minutes and try again.")
	}
	if _, err := s.auth.CheckPassword(ctx, p.Name, in.Body.Current); err != nil {
		if errors.Is(err, auth.ErrDenied) {
			return nil, huma.Error422UnprocessableEntity("The current password is wrong.")
		}
		s.logins.Return(attempt)
		return nil, s.failure(ctx, err)
	}
	s.logins.Return(attempt)
	h, err := s.auth.HashPassword(ctx, p.Name, in.Body.New)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if err := s.meta.SetPassword(ctx, p.UserID, h, in.Body.RevokeKeys); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "password.change", p.Name, map[string]any{"keys_revoked": in.Body.RevokeKeys})
	return &endOut{SetCookie: s.cookie("", -1)}, nil
}
