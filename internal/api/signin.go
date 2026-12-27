package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
)

// SignIn is whether accounts of this site may use their passwords.
type SignIn struct {
	Passwords bool       `json:"passwords" doc:"Whether accounts with a password can sign in"`
	Fixed     bool       `json:"fixed" doc:"BGPX_DISABLE_PASSWORD_LOGIN of the server decides, so it cannot be changed here"`
	Available bool       `json:"available" doc:"Whether there is another way to sign in, which it takes to turn passwords off"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

type signInIn struct {
	Body struct {
		Passwords bool `json:"passwords"`
	}
}

func (s *Server) signIn(ctx context.Context) (SignIn, error) {
	v := SignIn{Passwords: true, Available: s.cfg.SSO != nil || s.cfg.Proxy != nil}
	switch {
	case s.cfg.Passwords != nil:
		v.Passwords, v.Fixed = *s.cfg.Passwords, true
	case v.Available: // Or else a server that lost its identity provider would let nobody in.
		d, err := s.meta.SignIn(ctx)
		if err != nil {
			return v, err
		}
		v.Passwords, v.UpdatedBy, v.UpdatedAt = d.Passwords, d.UpdatedBy, d.UpdatedAt
	}
	return v, nil
}

func (s *Server) registerSignIn(api huma.API) {
	const tag = "Administration"
	add(api, auth.Admin, http.MethodGet, "/sign-in", "sign-in", "Whether passwords can be used to sign in", tag, func(ctx context.Context, _ *empty) (*out[SignIn], error) {
		v, err := s.signIn(ctx)
		return &out[SignIn]{v}, s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPut, "/sign-in", "set-sign-in", "Turn signing in with a password off or on. Off ends the sessions of accounts that have one", tag, s.setSignIn)
}

func (s *Server) setSignIn(ctx context.Context, in *signInIn) (*out[SignIn], error) {
	now, err := s.signIn(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	who := caller(ctx)
	switch {
	case now.Fixed:
		return nil, huma.Error409Conflict("BGPX_DISABLE_PASSWORD_LOGIN of the server decides this. Remove it there to change it here.")
	case !in.Body.Passwords && !now.Available:
		return nil, huma.Error409Conflict("Set up single sign-on first. Without it nobody could sign in.")
	case !in.Body.Passwords && who.Via != "sso" && who.Via != "proxy":
		return nil, huma.Error409Conflict("Sign in through single sign-on first. That shows that an administrator still gets in.")
	}
	if err := s.meta.SetSignIn(ctx, in.Body.Passwords, who.Name); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "sign-in.change", "", map[string]any{"passwords": in.Body.Passwords})
	v, err := s.signIn(ctx)
	return &out[SignIn]{v}, s.failure(ctx, err)
}
