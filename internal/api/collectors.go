package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/collector"
	"github.com/jvoss/bgpexplorer/internal/ingest"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/version"
)

const defaultImage = "ghcr.io/jvoss/bgpx-collector"

const noSecretKey = "Set BGPX_SECRET_KEY on the server first. It protects the key that the server proves itself with." //nolint:gosec // no secret, only its name

// The address becomes part of a command that people paste into a shell.
var hostPort = regexp.MustCompile(`^(\[[0-9a-fA-F:.]+\]|[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?):([0-9]{1,5})$`)

func (s *Server) registerCollectors(api huma.API) {
	const tag = "Collectors"
	type byID = struct {
		ID string `path:"id" maxLength:"100"`
	}
	type byKey = struct {
		Key string `path:"key" maxLength:"60" doc:"Fingerprint of the collector's key"`
	}
	done := func(ctx context.Context, action, target string, detail map[string]any, err error) (*empty, error) {
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, action, target, detail)
		return &empty{}, nil
	}
	add(api, auth.Viewer, http.MethodGet, "/collectors", "collectors", "List collectors", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.Collector]], error) {
		cs, err := s.meta.Collectors(ctx)
		return items(cs), s.failure(ctx, err)
	})
	add(api, auth.Admin, http.MethodPut, "/collectors/{id}", "update-collector", "Change what a collector does. Its sessions start again unless only the location changes", tag, func(ctx context.Context, in *struct {
		ID   string `path:"id" maxLength:"100"`
		Body CollectorInput
	}) (*empty, error) {
		c, err := settings(in.ID, &in.Body)
		if err != nil {
			return nil, err
		}
		return done(ctx, "collector.save", in.ID, map[string]any{"asn": c.ASN, "router_id": c.RouterID, "bmp_port": c.BMPPort, "location": c.Location}, s.meta.SaveSettings(ctx, c))
	})
	add(api, auth.Admin, http.MethodDelete, "/collectors/{id}", "delete-collector", "Forget a retired collector, its key and its routes. History stays", tag, func(ctx context.Context, in *byID) (*empty, error) {
		if err := s.removable(ctx, in.ID); err != nil {
			return nil, err
		}
		return done(ctx, "collector.delete", in.ID, nil, s.meta.DeleteCollector(ctx, in.ID))
	})
	add(api, auth.Admin, http.MethodPost, "/collectors/{id}/revoke", "revoke-collector", "Cut a collector off at once and withdraw its routes. It can be repeated", tag, func(ctx context.Context, in *byID) (*empty, error) {
		return done(ctx, "collector.revoke", in.ID, nil, s.meta.RevokeCollector(ctx, in.ID))
	})
	add(api, auth.Admin, http.MethodPost, "/collectors/{id}/restore", "restore-collector", "Let a collector in again", tag, func(ctx context.Context, in *byID) (*empty, error) {
		return done(ctx, "collector.restore", in.ID, nil, s.meta.RestoreCollector(ctx, in.ID))
	})
	add(api, auth.Admin, http.MethodGet, "/collector-joining", "collector-joining", "How collectors join, who asks to, and which codes are open", tag, s.joining)
	add(api, auth.Admin, http.MethodPut, "/collector-joining", "set-collector-joining", "Decide whether and from where collectors may ask to join", tag, s.setJoining)
	add(api, auth.Admin, http.MethodPost, "/collector-joining/server-key", "replace-server-key", "Give the server a new key. Every collector that joined has to be told its fingerprint, and keeps its own key", tag, func(ctx context.Context, _ *empty) (*empty, error) {
		fp, err := ingest.NewServerIdentity(ctx, s.meta, s.box)
		if errors.Is(err, alert.ErrNoKey) {
			return nil, huma.Error409Conflict(noSecretKey)
		}
		return done(ctx, "collector.server_key", "", map[string]any{"key": fp}, err)
	})
	add(api, auth.Admin, http.MethodPost, "/collector-joining/requests/{key}/accept", "accept-collector", "Let a collector in. Compare its key first", tag, func(ctx context.Context, in *struct {
		Key  string `path:"key" maxLength:"60"`
		Body NewCollector
	}) (*empty, error) {
		c, err := settings(in.Body.ID, &in.Body.CollectorInput)
		if err != nil {
			return nil, err
		}
		if err := s.meta.AcceptCollector(ctx, in.Key, c, in.Body.Replace); err != nil {
			return nil, s.joinFailure(ctx, err)
		}
		return done(ctx, "collector.accept", c.ID, map[string]any{"key": in.Key, "replace": in.Body.Replace}, nil)
	})
	add(api, auth.Admin, http.MethodPost, "/collector-joining/requests/{key}/refuse", "refuse-collector", "Turn a request down. The key cannot ask again", tag, func(ctx context.Context, in *byKey) (*empty, error) {
		return done(ctx, "collector.refuse", in.Key, nil, s.meta.RefuseCollector(ctx, in.Key))
	})
	add(api, auth.Admin, http.MethodPost, "/collector-joining/codes", "create-collector-code", "Make a code that lets one collector in without asking", tag, s.createCode)
	add(api, auth.Admin, http.MethodDelete, "/collector-joining/codes/{id}", "delete-collector-code", "Make a code useless", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		return done(ctx, "collector.code.delete", formatID(in.ID), nil, s.meta.DeleteCollectorCode(ctx, in.ID))
	})
}

// removable refuses to forget a collector that would come back by itself.
func (s *Server) removable(ctx context.Context, id string) error {
	cs, err := s.meta.Collectors(ctx)
	if err != nil {
		return s.failure(ctx, err)
	}
	for i := range cs {
		switch c := &cs[i]; {
		case c.ID != id || (c.Joined && !c.Certified):
		case c.Joined && !c.Revoked:
			return huma.Error409Conflict("A certificate for this name exists. If the collector were removed, that certificate would work again. Revoke its access instead.")
		case c.Revoked:
			return huma.Error409Conflict("A certificate for this name exists. If the collector were removed, it could connect again. Leave it here, revoked.")
		case c.Connected:
			return huma.Error409Conflict("Stop this collector first, or revoke its access.")
		}
	}
	return nil
}

// CollectorInput is what a collector does.
type CollectorInput struct {
	Location    string   `json:"location,omitempty" maxLength:"100" doc:"Where the collector stands"`
	ASN         uint32   `json:"asn,omitempty" doc:"0 speaks no BGP"`
	RouterID    string   `json:"router_id,omitempty" maxLength:"15" doc:"Looks like an IPv4 address. Needed for BGP"`
	Listen      []string `json:"listen,omitempty" maxItems:"20" doc:"Addresses to listen on. Empty means all of them"`
	BGPPort     int      `json:"bgp_port,omitempty" minimum:"0" maximum:"65535" doc:"0 means 179"`
	BMPPort     int      `json:"bmp_port,omitempty" minimum:"0" maximum:"65535" doc:"0 takes no BMP"`
	MaxPrefixes int      `json:"max_prefixes,omitempty" minimum:"0" maximum:"100000000" doc:"Of one router, 0 for the default"`
}

// NewCollector is a collector to let in.
type NewCollector struct {
	ID string `json:"id" minLength:"1" maxLength:"63" pattern:"^[a-z0-9][a-z0-9.-]*$" doc:"Lowercase letters, digits, dots and dashes. It cannot change later"`
	CollectorInput
	Replace bool `json:"replace,omitempty" doc:"Take the place of the collector that has this name. Its key or certificate stops working"`
}

func settings(id string, in *CollectorInput) (*metastore.CollectorSettings, error) {
	c := &metastore.CollectorSettings{ID: id, Location: strings.TrimSpace(in.Location), ASN: int64(in.ASN), RouterID: strings.TrimSpace(in.RouterID),
		Listen: trimmed(in.Listen), BGPPort: cmp.Or(in.BGPPort, 179), BMPPort: in.BMPPort, MaxPrefixes: in.MaxPrefixes}
	if err := plainName("location", c.Location); err != nil {
		return nil, err
	}
	if err := collector.CheckSettings(ingest.SettingsMessage(c)); err != nil {
		return nil, huma.Error422UnprocessableEntity("Not saved: " + err.Error() + ".")
	}
	return c, nil
}

func (s *Server) joinFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, metastore.ErrConflict):
		return huma.Error409Conflict("There is a collector with this name already. Choose another name, or replace that one.")
	case errors.Is(err, metastore.ErrNotFound):
		return huma.Error404NotFound("Nobody asks to join with this key any more.")
	}
	return s.failure(ctx, err)
}

type joiningOut struct {
	metastore.Joining
	Problem    string                    `json:"problem,omitempty" doc:"Why collectors cannot join with a key"`
	Unreadable bool                      `json:"unreadable,omitempty" doc:"A new server key would help"`
	Image      string                    `json:"image" doc:"The container image of the collector that fits this server"`
	Requests   []metastore.CollectorKey  `json:"requests" doc:"Who asks, or was refused"`
	Codes      []metastore.CollectorCode `json:"codes" doc:"Codes that were not used yet"`
}

func (s *Server) joining(ctx context.Context, _ *empty) (*out[joiningOut], error) {
	o := joiningOut{Image: s.cfg.CollectorImage}
	if o.Image == "" {
		o.Image = defaultImage + ":" + version.Version
		if version.Version == "dev" {
			o.Image = "bgpx-collector:dev"
		}
	}
	// The key is made here if collectors have not needed it yet.
	if _, err := ingest.ServerIdentity(ctx, s.meta, s.box); err != nil {
		switch {
		case errors.Is(err, metastore.ErrUnavailable):
			return nil, s.failure(ctx, err)
		case errors.Is(err, alert.ErrNoKey):
			o.Problem = noSecretKey
		default:
			s.log.Error("could not read the server's key for collectors", "error", err)
			o.Problem = "The server's key cannot be read. Was BGPX_SECRET_KEY changed? Set the old one again, or make a new server key."
			o.Unreadable = true
		}
	}
	var err error
	if o.Joining, err = s.meta.Joining(ctx); err != nil {
		return nil, s.failure(ctx, err)
	}
	if o.Requests, err = s.meta.CollectorRequests(ctx); err != nil {
		return nil, s.failure(ctx, err)
	}
	o.Codes, err = s.meta.CollectorCodes(ctx)
	return &out[joiningOut]{o}, s.failure(ctx, err)
}

func (s *Server) setJoining(ctx context.Context, in *struct {
	Body struct {
		Enabled bool     `json:"enabled"`
		Ranges  []string `json:"ranges,omitempty" maxItems:"200" doc:"Empty means from anywhere"`
		Address string   `json:"address,omitempty" maxLength:"260" doc:"Such as bgp.example.net:7443"`
	}
}) (*empty, error) {
	j := &metastore.Joining{Enabled: in.Body.Enabled, Ranges: []string{}, Address: strings.TrimSpace(in.Body.Address)}
	if m := hostPort.FindStringSubmatch(j.Address); j.Address != "" {
		if m == nil {
			return nil, huma.Error422UnprocessableEntity("The address must be a name or an IP address with a port, such as bgp.example.net:7443.")
		}
		if n, err := strconv.Atoi(m[3]); err != nil || n < 1 || n > 65535 {
			return nil, huma.Error422UnprocessableEntity("The port must be a number from 1 to 65535.")
		}
	}
	for _, r := range trimmed(in.Body.Ranges) {
		p, err := netip.ParsePrefix(r)
		if a, aerr := netip.ParseAddr(r); aerr == nil {
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		if err != nil {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("%q is neither an IP address nor a range such as 10.1.0.0/16.", r))
		}
		j.Ranges = append(j.Ranges, p.Masked().String())
	}
	if err := s.meta.SetJoining(ctx, j); err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "collector.joining", "", map[string]any{"enabled": j.Enabled, "ranges": j.Ranges, "address": j.Address})
	return &empty{}, nil
}

type codeOut struct {
	Code      string    `json:"code" doc:"Shown only now"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) createCode(ctx context.Context, in *struct {
	Body struct {
		NewCollector
		Hours int `json:"hours,omitempty" minimum:"1" maximum:"168" default:"24" doc:"How long the code works"`
	}
}) (*out[codeOut], error) {
	c, err := settings(in.Body.ID, &in.Body.CollectorInput)
	if err != nil {
		return nil, err
	}
	code := rand.Text()
	x := &metastore.CollectorCode{Settings: *c, Replace: in.Body.Replace, CreatedBy: caller(ctx).Name, ExpiresAt: time.Now().Add(time.Duration(in.Body.Hours) * time.Hour)}
	if err := s.meta.AddCollectorCode(ctx, ingest.HashCode(code), x); err != nil {
		return nil, s.joinFailure(ctx, err)
	}
	s.audit(ctx, "collector.code.create", c.ID, map[string]any{"hours": in.Body.Hours, "replace": in.Body.Replace})
	return &out[codeOut]{codeOut{Code: code, ExpiresAt: x.ExpiresAt}}, nil
}
