package api

import (
	"cmp"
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
	Enabled  bool           `json:"enabled"`
	URL      string         `json:"url"`
	HasToken bool           `json:"has_token"`
	CA       string         `json:"ca" doc:"Certificate authority in PEM format, for servers with an internal certificate"`
	Ranges   []netip.Prefix `json:"ranges" doc:"The only addresses that NetBox is asked about"`
	NetBoxPlaces
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// NetBoxPlaces chooses what gives routers their location.
type NetBoxPlaces struct {
	Places      string `json:"places,omitempty" enum:"site,location,site-group,region,facility,site-custom,device-custom" doc:"The field of NetBox that gives routers their location, where nobody set one here. Left out, none does"`
	PlacesField string `json:"places_field,omitempty" maxLength:"100" doc:"Name of the custom field, for site-custom and device-custom"`
	PlacesEvery int    `json:"places_every,omitempty" minimum:"5" maximum:"10080" doc:"Minutes between two syncs. Left out, 60. New routers are looked up within a minute"`
}

// NetBoxInput changes the setting.
type NetBoxInput struct {
	Enabled bool           `json:"enabled"`
	URL     string         `json:"url" maxLength:"500" doc:"Where NetBox runs, for example https://netbox.example.net"`
	Token   *string        `json:"token,omitempty" maxLength:"500" doc:"A token that may only read. Leave it out to keep the current one"`
	CA      string         `json:"ca" maxLength:"100000" doc:"Certificate authority in PEM format. Empty means the public ones"`
	Ranges  []netip.Prefix `json:"ranges" maxItems:"1000" doc:"The only addresses that NetBox is asked about"`
	NetBoxPlaces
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
		s.audit(ctx, "netbox.change", n.URL, map[string]any{"enabled": n.Enabled, "ranges": n.Ranges, "new_token": in.Body.Token != nil, "places": n.Places, "places_field": n.PlacesField})
		saved, err := s.meta.NetBox(ctx)
		return &out[NetBoxOut]{shownNetBox(&saved)}, s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPost, "/netbox/test", "test-netbox", "Try a connection to NetBox without saving it", at, s.testNetBox)
	add(api, auth.Viewer, http.MethodGet, "/netbox/places", "netbox-places", "Where NetBox says that the routers are", at, func(ctx context.Context, _ *empty) (*out[placesOut], error) {
		n, err := s.meta.NetBox(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		return s.places(ctx, &n, false)
	})
	add(api, auth.Admin, http.MethodPost, "/netbox/places/preview", "preview-netbox-places", "Show which locations a setting would give, without saving it", at, func(ctx context.Context, in *netboxIn) (*out[placesOut], error) {
		n, _, err := s.netboxFrom(ctx, &in.Body)
		if err != nil {
			return nil, err
		}
		if n.Places == "" {
			return nil, huma.Error422UnprocessableEntity("Choose what gives routers their location.")
		}
		return s.places(ctx, n, true)
	})
	add(api, auth.Admin, http.MethodPost, "/netbox/places/sync", "sync-netbox-places", "Look up all routers in NetBox now", at, func(ctx context.Context, _ *empty) (*empty, error) {
		if err := s.netbox.Sync(ctx, s.meta, time.Now(), true); err != nil {
			s.log.Warn("the sync with NetBox failed", "error", err)
			return nil, huma.Error502BadGateway("The locations were kept as they are. " + placesProblem(err))
		}
		s.audit(ctx, "netbox.sync", "", nil)
		return &empty{}, nil
	})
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

// RouterLocation compares what people and NetBox say about one router.
type RouterLocation struct {
	Router   string `json:"router"`
	Address  string `json:"address"`
	Device   string `json:"device,omitempty" doc:"What NetBox calls it"`
	NetBox   string `json:"netbox,omitempty" doc:"Location from NetBox"`
	Given    string `json:"given,omitempty" doc:"Location that was set here, which comes first"`
	Location string `json:"location,omitempty" doc:"The one that counts"`
}

type placesOut struct {
	Items    []RouterLocation `json:"items"`
	SyncedAt *time.Time       `json:"synced_at,omitempty"`
	Problem  string           `json:"problem,omitempty" doc:"Why the last sync did not work"`
}

func placesProblem(err error) string {
	if errors.Is(err, netbox.ErrShrunk) || errors.Is(err, netbox.ErrDenied) {
		return "The reason: " + err.Error() + "."
	}
	return "NetBox did not give a usable answer."
}

// places lists the routers with their locations, as stored or as NetBox says
// now.
func (s *Server) places(ctx context.Context, n *metastore.NetBox, ask bool) (*out[placesOut], error) {
	rs, err := s.meta.RouterPlaces(ctx, time.Now().Add(time.Hour))
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	o := placesOut{Items: make([]RouterLocation, len(rs))}
	if ask {
		if rs, err = s.netbox.Places(ctx, n, rs); err != nil {
			s.log.Warn("the preview of NetBox locations failed", "error", err)
			return nil, huma.Error422UnprocessableEntity("NetBox cannot be used: " + err.Error())
		}
	} else if n.Places != "" {
		o.Problem = n.PlacesError
		if o.SyncedAt, err = s.meta.PlacesSynced(ctx); err != nil {
			return nil, s.failure(ctx, err)
		}
	}
	for i := range rs {
		r := &rs[i]
		o.Items[i] = RouterLocation{Router: r.Name, Address: r.Router, Device: r.Device, NetBox: r.Location, Given: r.Given, Location: cmp.Or(r.Given, r.Location)}
	}
	return &out[placesOut]{o}, nil
}

func shownNetBox(n *metastore.NetBox) NetBoxOut {
	o := NetBoxOut{Enabled: n.Enabled, URL: n.URL, HasToken: len(n.Token) > 0, CA: n.CA, Ranges: n.Ranges, NetBoxPlaces: NetBoxPlaces{n.Places, n.PlacesField, n.PlacesEvery}, UpdatedBy: n.UpdatedBy}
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
	n := &metastore.NetBox{Enabled: in.Enabled, CA: strings.TrimSpace(in.CA), URL: strings.TrimSuffix(strings.TrimSpace(in.URL), "/"), Token: old.Token, Places: in.Places, PlacesEvery: in.PlacesEvery, UpdatedBy: caller(ctx).Name}
	if in.Places == netbox.PlaceSiteCustom || in.Places == netbox.PlaceDeviceCustom {
		if n.PlacesField = strings.TrimSpace(in.PlacesField); n.PlacesField == "" {
			return nil, "", huma.Error422UnprocessableEntity("Name the custom field that holds the location.")
		}
	}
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
