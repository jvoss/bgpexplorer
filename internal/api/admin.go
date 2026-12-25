package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

func (s *Server) registerAdmin(api huma.API) {
	const tag = "Administration"
	s.registerOwnKeys(api)
	add(api, auth.Admin, http.MethodGet, "/server-settings", "server-settings", "What the server was started with, without secrets", tag, func(context.Context, *empty) (*out[list[Setting]], error) {
		return items(s.cfg.Settings), nil
	})
	add(api, auth.Admin, http.MethodGet, "/users", "users", "Search accounts, with what each may do right now", tag, s.people)
	add(api, auth.Admin, http.MethodGet, "/groups", "groups", "Search the groups of the identity provider that have been seen", tag, s.groups)
	add(api, auth.Admin, http.MethodDelete, "/users/{id}/sessions", "sign-out-user", "End every session of an account", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		u, err := s.meta.User(ctx, in.ID)
		if err == nil {
			err = s.meta.SignOut(ctx, in.ID)
		}
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "user.sign-out", u.Username, nil)
		return &empty{}, nil
	})
	add(api, auth.Admin, http.MethodPost, "/users", "create-user", "Add a user", tag, s.createUser)
	add(api, auth.Admin, http.MethodPatch, "/users/{id}", "update-user", "Change a user's role or access", tag, s.updateUser)
	add(api, auth.Admin, http.MethodPut, "/users/{id}/password", "reset-password", "Set a user's password", tag, s.resetPassword)
	add(api, auth.Admin, http.MethodGet, "/api-keys", "api-keys", "Search API keys, newest first", tag, func(ctx context.Context, in *struct {
		Q      string `query:"q" maxLength:"100" doc:"Text in the name, the creator or the first characters"`
		State  string `query:"state" enum:"usable,ended" doc:"ended means revoked or expired"`
		Before int64  `query:"before" minimum:"0" doc:"Continue below this ID"`
		Limit  int    `query:"limit" default:"100" minimum:"1" maximum:"500"`
	}) (*out[keyList], error) {
		ks, err := s.meta.APIKeys(ctx, strings.TrimSpace(in.Q), in.State, in.Before, in.Limit)
		return &out[keyList]{keyList{ks, s.cfg.LastingKeys}}, s.failure(ctx, err)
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
		Who    string `query:"who" maxLength:"100" doc:"Exact name of an account, key or guest"`
		Action string `query:"action" maxLength:"100" doc:"Exact action, for example login.failed"`
		Before int64  `query:"before" minimum:"0" doc:"Continue below this ID"`
		Limit  int    `query:"limit" default:"100" minimum:"1" maximum:"500"`
	}) (*out[list[metastore.AuditEntry]], error) {
		es, err := s.meta.AuditLog(ctx, strings.TrimSpace(in.Who), in.Action, in.Before, in.Limit)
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
		Password   string `json:"password" minLength:"12" maxLength:"256"`
		RevokeKeys bool   `json:"revoke_keys,omitempty" doc:"Also revoke the personal API keys of the account. Otherwise they keep working"`
	}
}) (*empty, error) {
	u, err := s.meta.User(ctx, in.ID)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if u.SSO {
		return nil, huma.Error409Conflict("This account signs in through the identity provider and has no password here.")
	}
	h, err := s.auth.HashPassword(ctx, u.Username, in.Body.Password)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if err := s.meta.SetPassword(ctx, in.ID, h, in.Body.RevokeKeys); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "user.password", u.Username, map[string]any{"keys_revoked": in.Body.RevokeKeys})
	return &empty{}, nil
}

// envRoles are the roles that the configuration of the server gives to groups.
func (s *Server) envRoles() []metastore.GroupRole {
	r := &s.cfg.Roles
	return []metastore.GroupRole{{Role: string(auth.Viewer), Groups: r.Viewers}, {Role: string(auth.Operator), Groups: r.Operators}, {Role: string(auth.Admin), Groups: r.Admins}}
}

type counted[T any] struct {
	Items []T `json:"items"`
	Total int `json:"total" doc:"Matches in all"`
}

type peopleIn struct {
	Q      string `query:"q" maxLength:"100" doc:"Text in the name"`
	Group  string `query:"group" maxLength:"300" doc:"Exact name of a group"`
	Kind   string `query:"kind" enum:"local,sso"`
	State  string `query:"state" enum:"active,disabled"`
	Access string `query:"access" enum:"none,limited,viewer,operator,admin" doc:"What they may do now"`
	Idle   int    `query:"idle_days" minimum:"0" maximum:"3650" doc:"Not signed in for this many days"`
	After  string `query:"after" maxLength:"100" doc:"Continue after this name"`
	Limit  int    `query:"limit" default:"100" minimum:"1" maximum:"500"`
}

func (s *Server) people(ctx context.Context, in *peopleIn) (*out[counted[metastore.Person]], error) {
	ps, n, err := s.meta.People(ctx, s.envRoles(), &metastore.PeopleFilter{Text: strings.TrimSpace(in.Q), Group: in.Group, Kind: in.Kind, State: in.State,
		Access: in.Access, IdleDays: in.Idle, After: in.After, Limit: in.Limit})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[counted[metastore.Person]]{counted[metastore.Person]{ps, n}}, nil
}

func (s *Server) groups(ctx context.Context, in *struct {
	Q      string `query:"q" maxLength:"100" doc:"Text in the name"`
	Access string `query:"access" enum:"none,limited,viewer,operator,admin" doc:"What the group alone gives"`
	After  string `query:"after" maxLength:"300" doc:"Continue after this name"`
	Limit  int    `query:"limit" default:"100" minimum:"1" maximum:"500"`
}) (*out[counted[metastore.Group]], error) {
	gs, n, err := s.meta.Groups(ctx, s.envRoles(), strings.TrimSpace(in.Q), in.Access, in.After, in.Limit)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	return &out[counted[metastore.Group]]{counted[metastore.Group]{gs, n}}, nil
}

type keyList struct {
	Items   []metastore.APIKey `json:"items"`
	Lasting bool               `json:"lasting_allowed" doc:"Whether new keys may be made that never expire"`
}

type newKey struct {
	Key    metastore.APIKey `json:"key"`
	Secret string           `json:"secret" doc:"Shown once. Store it now"`
}

// NewKeyInput describes an API key to make.
type NewKeyInput struct {
	Name string `json:"name" minLength:"1" maxLength:"100"`
	Role string `json:"role" enum:"viewer,operator" doc:"For a personal key, the most it can do"`
	Days int    `json:"expires_in_days" minimum:"0" maximum:"365" doc:"0 means never, which the server has to allow"`
}

type newKeyIn struct{ Body NewKeyInput }

func (s *Server) makeKey(ctx context.Context, in *NewKeyInput, owner *int64) (*out[newKey], error) {
	k := metastore.APIKey{Name: strings.TrimSpace(in.Name), Role: in.Role, UserID: owner, CreatedBy: caller(ctx).Name}
	switch {
	case k.Name == "":
		return nil, huma.Error422UnprocessableEntity("Give the key a name.")
	case in.Days > 0:
		t := time.Now().Add(time.Duration(in.Days) * 24 * time.Hour)
		k.ExpiresAt = &t
	case !s.cfg.LastingKeys:
		return nil, huma.Error422UnprocessableEntity("API keys must expire here. Choose between 1 and 365 days.")
	}
	made, secret, err := s.auth.CreateKey(ctx, &k)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "key.create", made.Name, map[string]any{"role": made.Role, "personal": made.Personal, "expires_at": made.ExpiresAt})
	return &out[newKey]{newKey{made, secret}}, nil
}

func (s *Server) createKey(ctx context.Context, in *newKeyIn) (*out[newKey], error) {
	return s.makeKey(ctx, &in.Body, nil)
}

const maxOwnKeys = 20

type ownKeys struct {
	Items      []metastore.APIKey `json:"items"`
	Allowed    bool               `json:"allowed" doc:"Whether you can make keys"`
	Lasting    bool               `json:"lasting_allowed" doc:"Whether new keys may be made that never expire"`
	PauseAfter int                `json:"pause_after_days" doc:"Keys pause when you have not signed in for so many days. 0 means that they do not"`
	MCP        bool               `json:"mcp" doc:"Whether agents can use the tools at /mcp"`
}

// mayOwnKeys keeps a stolen key from making itself permanent, and leaves out
// callers without an account that a key could belong to.
func (s *Server) mayOwnKeys(p *auth.Principal) bool {
	return s.cfg.PersonalKeys && p.UserID > 0 && (p.Via == "session" || p.Via == "sso")
}

func (s *Server) registerOwnKeys(api huma.API) {
	const tag = "Account"
	add(api, auth.Viewer, http.MethodGet, "/auth/keys", "own-keys", "Your API keys", tag, func(ctx context.Context, _ *empty) (*out[ownKeys], error) {
		p := caller(ctx)
		o := ownKeys{Items: []metastore.APIKey{}, Allowed: s.mayOwnKeys(&p), Lasting: s.cfg.LastingKeys, MCP: !s.cfg.NoMCP}
		if p.SSO {
			o.PauseAfter = int(s.cfg.KeysPauseAfter / (24 * time.Hour))
		}
		if p.UserID == 0 {
			return &out[ownKeys]{o}, nil
		}
		var err error
		o.Items, err = s.meta.PersonalKeys(ctx, p.UserID)
		return &out[ownKeys]{o}, s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodPost, "/auth/keys", "create-own-key", "Make an API key for yourself", tag, func(ctx context.Context, in *newKeyIn) (*out[newKey], error) {
		p := caller(ctx)
		if !s.mayOwnKeys(&p) {
			return nil, huma.Error403Forbidden("You can make keys only while signed in with an account of your own, and if the server allows it.")
		}
		ks, err := s.meta.PersonalKeys(ctx, p.UserID)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		if len(ks) >= maxOwnKeys {
			return nil, huma.Error409Conflict("You have 20 keys. Revoke one that you no longer need.")
		}
		return s.makeKey(ctx, &in.Body, &p.UserID)
	})
	add(api, auth.Viewer, http.MethodDelete, "/auth/keys/{id}", "revoke-own-key", "Revoke one of your API keys", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if caller(ctx).Via == "key" { // A key that can only look must not stop the others.
			return nil, huma.Error403Forbidden("Sign in to revoke a key. A key cannot do it.")
		}
		if err := s.meta.RevokePersonalKey(ctx, caller(ctx).UserID, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "key.revoke", formatID(in.ID), nil)
		return &empty{}, nil
	})
}

// Setting is one value that the server was started with.
type Setting struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty" doc:"Empty if it is not set, or a secret"`
	Set    bool   `json:"set" doc:"Whether it comes from the environment rather than the defaults"`
	Secret bool   `json:"secret"`
}
