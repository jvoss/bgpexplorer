package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/netbox"
	"github.com/jvoss/bgpexplorer/internal/search"
)

// NetBoxOut is the setting without its secret.
type NetBoxOut struct {
	Enabled   bool           `json:"enabled"`
	URL       string         `json:"url"`
	HasToken  bool           `json:"has_token"`
	CA        string         `json:"ca" doc:"Certificate authority in PEM format, for servers with an internal certificate"`
	Ranges    []netip.Prefix `json:"ranges" doc:"The only addresses that NetBox is asked about"`
	UpdatedBy string         `json:"updated_by,omitempty"`
	UpdatedAt *time.Time     `json:"updated_at,omitempty"`
}

// NetBoxInput changes the setting.
type NetBoxInput struct {
	Enabled bool           `json:"enabled"`
	URL     string         `json:"url" maxLength:"500" doc:"Where NetBox runs, for example https://netbox.example.net"`
	Token   *string        `json:"token,omitempty" maxLength:"500" doc:"A token that may only read. Leave it out to keep the current one"`
	CA      string         `json:"ca" maxLength:"100000" doc:"Certificate authority in PEM format. Empty means the public ones"`
	Ranges  []netip.Prefix `json:"ranges" maxItems:"1000" doc:"The only addresses that NetBox is asked about"`
}

type netboxIn struct{ Body NetBoxInput }

func (s *Server) registerNetBox(api huma.API) {
	const at = "NetBox"
	add(api, auth.Viewer, http.MethodGet, "/netbox", "netbox", "Whether NetBox is in use, and for which ranges", at, func(ctx context.Context, _ *empty) (*out[NetBoxOut], error) {
		n, err := s.meta.NetBox(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		return &out[NetBoxOut]{shownNetBox(&n)}, nil
	})
	add(api, auth.Admin, http.MethodPut, "/netbox", "set-netbox", "Connect to NetBox, or stop using it", at, func(ctx context.Context, in *netboxIn) (*out[NetBoxOut], error) {
		n, _, err := s.netboxFrom(ctx, &in.Body)
		if err != nil {
			return nil, err
		}
		if err := s.meta.SetNetBox(ctx, n); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "netbox.change", n.URL, map[string]any{"enabled": n.Enabled, "ranges": n.Ranges, "new_token": in.Body.Token != nil})
		saved, err := s.meta.NetBox(ctx)
		return &out[NetBoxOut]{shownNetBox(&saved)}, s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPost, "/netbox/test", "test-netbox", "Try a connection to NetBox without saving it", at, s.testNetBox)
	add(api, auth.Viewer, http.MethodGet, "/netbox/addresses", "netbox-addresses", "What NetBox knows about addresses", at, func(ctx context.Context, in *struct {
		Address []string `query:"address,explode" minItems:"1" maxItems:"200" doc:"Can be given more than once. Those outside of the ranges are left out"`
	}) (*out[list[netbox.NetBoxAddress]], error) {
		addrs := make([]netip.Addr, 0, len(in.Address))
		for _, t := range in.Address {
			if a, err := netip.ParseAddr(t); err == nil {
				addrs = append(addrs, a)
			}
		}
		found, err := s.netbox.Addresses(ctx, addrs)
		if err != nil && len(found) == 0 {
			return nil, s.netboxFailure(ctx, err)
		}
		return items(found), nil
	})
	add(api, auth.Viewer, http.MethodGet, "/netbox/prefixes", "netbox-prefixes", "The entries of NetBox that contain an address or prefix, the most specific first", at, func(ctx context.Context, in *struct {
		Resource string `query:"resource" required:"true" doc:"Address or prefix"`
	}) (*out[list[netbox.NetBoxPrefix]], error) {
		f, err := search.Parse("covering:"+strings.ReplaceAll(in.Resource, " ", ""), search.Lookup{})
		if err != nil || !f.Prefix.IsValid() {
			return nil, huma.Error422UnprocessableEntity("Send an address or a prefix.")
		}
		found, err := s.netbox.Prefixes(ctx, f.Prefix)
		if errors.Is(err, netbox.ErrRange) {
			return items([]netbox.NetBoxPrefix{}), nil
		}
		return items(found), s.netboxFailure(ctx, err)
	})
}

func shownNetBox(n *metastore.NetBox) NetBoxOut {
	o := NetBoxOut{Enabled: n.Enabled, URL: n.URL, HasToken: len(n.Token) > 0, CA: n.CA, Ranges: n.Ranges, UpdatedBy: n.UpdatedBy}
	if !n.UpdatedAt.IsZero() {
		o.UpdatedAt = &n.UpdatedAt
	}
	return o
}

func (s *Server) netboxFailure(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, netbox.ErrOff):
		return huma.Error409Conflict("NetBox is not in use here.")
	}
	s.log.WarnContext(ctx, "NetBox did not answer", "error", err)
	return huma.Error502BadGateway("NetBox did not give a usable answer.")
}

// netboxFrom checks new settings. It returns the token in the clear as well.
func (s *Server) netboxFrom(ctx context.Context, in *NetBoxInput) (*metastore.NetBox, string, error) {
	old, err := s.meta.NetBox(ctx)
	if err != nil {
		return nil, "", s.failure(ctx, err)
	}
	n := &metastore.NetBox{Enabled: in.Enabled, CA: strings.TrimSpace(in.CA), URL: strings.TrimSuffix(strings.TrimSpace(in.URL), "/"), Token: old.Token, UpdatedBy: caller(ctx).Name}
	u, err := url.Parse(n.URL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, "", huma.Error422UnprocessableEntity("Enter the full address of NetBox, for example https://netbox.example.net.")
	}
	if _, err := netbox.HTTPClient(n.CA); err != nil {
		return nil, "", huma.Error422UnprocessableEntity("The certificate must be in PEM format.")
	}
	for _, r := range in.Ranges {
		if !r.IsValid() || r.Addr().Is4In6() {
			return nil, "", huma.Error422UnprocessableEntity("Every range must be a prefix, for example 10.0.0.0/8.")
		}
		n.Ranges = append(n.Ranges, r.Masked())
	}
	if n.Enabled && len(n.Ranges) == 0 {
		return nil, "", huma.Error422UnprocessableEntity("Name at least one range that NetBox knows about.")
	}
	var token string
	switch {
	case in.Token != nil && strings.TrimSpace(*in.Token) != "":
		token = strings.TrimSpace(*in.Token)
		if n.Token, err = s.box.SealText(netbox.TokenPurpose, token); err != nil {
			return nil, "", s.failure(ctx, err)
		}
	case len(old.Token) == 0:
		return nil, "", huma.Error422UnprocessableEntity("Enter an API token from NetBox.")
	case n.URL != old.URL: // Otherwise a wrong address could collect it.
		return nil, "", huma.Error422UnprocessableEntity("Enter the token again, because the address has changed.")
	default:
		if token, err = s.box.OpenText(netbox.TokenPurpose, old.Token); err != nil {
			return nil, "", huma.Error422UnprocessableEntity("The saved token cannot be read any more. Enter it again.")
		}
	}
	return n, token, nil
}

func (s *Server) testNetBox(ctx context.Context, in *netboxIn) (*out[struct {
	Version string `json:"version" doc:"Version of NetBox"`
}], error) {
	n, token, err := s.netboxFrom(ctx, &in.Body)
	if err != nil {
		return nil, err
	}
	v, err := netbox.Test(ctx, n.URL, token, n.CA)
	if err != nil {
		s.log.Warn("the test of NetBox failed", "error", err)
		return nil, huma.Error422UnprocessableEntity("NetBox cannot be used: " + err.Error())
	}
	o := &out[struct {
		Version string `json:"version" doc:"Version of NetBox"`
	}]{}
	o.Body.Version = v
	return o, nil
}
