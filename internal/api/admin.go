package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

func (s *Server) registerAdmin(api huma.API) {
	const tag = "Administration"
	add(api, auth.Admin, http.MethodGet, "/users", "users", "List users", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.User]], error) {
		us, err := s.meta.Users(ctx)
		return items(us), s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPost, "/users", "create-user", "Add a user", tag, s.createUser)
	add(api, auth.Admin, http.MethodPatch, "/users/{id}", "update-user", "Change a user's role or access", tag, s.updateUser)
	add(api, auth.Admin, http.MethodPut, "/users/{id}/password", "reset-password", "Set a user's password", tag, s.resetPassword)
	add(api, auth.Admin, http.MethodGet, "/api-keys", "api-keys", "List API keys", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.APIKey]], error) {
		ks, err := s.meta.APIKeys(ctx)
		return items(ks), s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPost, "/api-keys", "create-api-key", "Create an API key", tag, s.createKey)
	add(api, auth.Admin, http.MethodDelete, "/api-keys/{id}", "revoke-api-key", "Revoke an API key", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.RevokeAPIKey(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "key.revoke", formatID(in.ID), nil)
		return &empty{}, nil
	})
	add(api, auth.Admin, http.MethodGet, "/audit", "audit-log", "Who did what, newest first", tag, func(ctx context.Context, in *struct {
		Before int64 `query:"before" minimum:"0"`
		Limit  int   `query:"limit" default:"100" minimum:"1" maximum:"500"`
	}) (*out[list[metastore.AuditEntry]], error) {
		es, err := s.meta.AuditLog(ctx, in.Before, in.Limit)
		return items(es), s.failure(ctx, err)
	})
}

func (s *Server) createUser(ctx context.Context, in *struct {
	Body struct {
		Username string `json:"username" minLength:"2" maxLength:"64" pattern:"^[A-Za-z0-9._@-]+$" patternDescription:"letters, digits, dots, underscores, at signs and hyphens"`
		Password string `json:"password" minLength:"12" maxLength:"256"`
		Role     string `json:"role" enum:"viewer,operator,admin"`
	}
}) (*out[metastore.User], error) {
	h, err := s.auth.HashPassword(ctx, in.Body.Username, in.Body.Password)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	u, err := s.meta.CreateUser(ctx, in.Body.Username, h, in.Body.Role)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "user.create", u.Username, map[string]any{"role": u.Role})
	return &out[metastore.User]{u}, nil
}

func (s *Server) updateUser(ctx context.Context, in *struct {
	IDInput
	Body struct {
		Role     string `json:"role" enum:"limited,viewer,operator,admin" doc:"Ignored for people of an identity provider, whose groups decide"`
		Disabled bool   `json:"disabled"`
	}
}) (*empty, error) {
	if err := s.meta.UpdateUser(ctx, in.ID, in.Body.Role, in.Body.Disabled); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "user.update", formatID(in.ID), map[string]any{"role": in.Body.Role, "disabled": in.Body.Disabled})
	return &empty{}, nil
}

func (s *Server) resetPassword(ctx context.Context, in *struct {
	IDInput
	Body struct {
		Password string `json:"password" minLength:"12" maxLength:"256"`
	}
}) (*empty, error) {
	us, err := s.meta.Users(ctx)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	for i := range us {
		if us[i].ID != in.ID {
			continue
		}
		if us[i].SSO {
			return nil, huma.Error409Conflict("This account signs in through the identity provider and has no password here.")
		}
		h, err := s.auth.HashPassword(ctx, us[i].Username, in.Body.Password)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		if err := s.meta.SetPassword(ctx, in.ID, h); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "user.password", us[i].Username, nil)
		return &empty{}, nil
	}
	return nil, huma.Error404NotFound("Not found.")
}

type newKey struct {
	Key    metastore.APIKey `json:"key"`
	Secret string           `json:"secret" doc:"Shown once. Store it now"`
}

func (s *Server) createKey(ctx context.Context, in *struct {
	Body struct {
		Name string `json:"name" minLength:"1" maxLength:"100"`
		Role string `json:"role" enum:"viewer,operator"`
		Days int    `json:"expires_in_days" minimum:"1" maximum:"365"`
	}
}) (*out[newKey], error) {
	k, secret, err := s.auth.CreateKey(ctx, in.Body.Name, auth.Role(in.Body.Role), caller(ctx).Name, time.Now().Add(time.Duration(in.Body.Days)*24*time.Hour))
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "key.create", k.Name, map[string]any{"role": k.Role, "expires_at": k.ExpiresAt})
	return &out[newKey]{newKey{k, secret}}, nil
}
