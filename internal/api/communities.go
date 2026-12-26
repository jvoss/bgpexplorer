package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/communities"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// CommunityInput is the editable part of an explanation.
type CommunityInput struct {
	Pattern string `json:"pattern" minLength:"3" maxLength:"60" doc:"65500:100, 65500:1:200, a range as in 65500:0-100, x for one digit, or nnn for any number"`
	Text    string `json:"text" minLength:"1" maxLength:"300" doc:"What it means. $0, $1 and so on stand for what the wildcards match"`
}

// CommunityMeaning explains one community.
type CommunityMeaning struct {
	Community string `json:"community"`
	Text      string `json:"text" doc:"Empty when nobody explained it"`
}

type ownCommunities struct {
	Items        []metastore.CommunityName `json:"items"`
	Public       int                       `json:"public" doc:"How many entries the public list holds"`
	PublicLoaded *time.Time                `json:"public_loaded_at,omitempty"`
}

type communityIndex struct {
	*communities.Index
	public int
	loaded *time.Time
	own    []communities.Entry
}

// communityIndex notices changes within seconds. The index is only built again if
// there are any, because every query for routes needs it.
func (s *Server) communityIndex(ctx context.Context) (communityIndex, error) {
	return remember(ctx, &s.cache, "communities", 10*time.Second, func(ctx context.Context) (communityIndex, error) {
		own, err := s.meta.Communities(ctx)
		if err != nil {
			return communityIndex{}, err
		}
		mine := make([]communities.Entry, len(own))
		for i := range own {
			mine[i] = communities.Entry{Pattern: own[i].Pattern, Text: own[i].Text}
		}
		all, loaded, err := s.publicCommunities(ctx)
		if err != nil {
			return communityIndex{}, err
		}
		if old := s.communities.Load(); old != nil && slices.Equal(old.own, mine) && old.public == len(all) && same(old.loaded, loaded) {
			return *old, nil
		}
		x := communityIndex{communities.NewIndex(mine, all), len(all), loaded, mine}
		s.communities.Store(&x)
		return x, nil
	})
}

func same(a, b *time.Time) bool { return a == b || (a != nil && b != nil && a.Equal(*b)) }

// standard knows only what everybody may.
var standard = communities.NewIndex()

// explain says what communities mean, for the routes that a query returns. The
// texts are written for colleagues and may name customers, so with limited
// access the rule has to allow them.
func (s *Server) explain(ctx context.Context) func(string) string {
	if v := scoped(ctx); v != nil && !v.rule.Communities {
		return standard.Find
	}
	x, err := s.communityIndex(ctx)
	if err != nil {
		s.log.Warn("could not read what communities mean", "error", err)
		return standard.Find // Routes without the rest are better than none.
	}
	return x.Find
}

// publicCommunities reads the long list only when it was replaced.
func (s *Server) publicCommunities(ctx context.Context) ([]communities.Entry, *time.Time, error) {
	type loaded struct {
		es []communities.Entry
		at *time.Time
	}
	l, err := remember(ctx, &s.cache, "public communities", 5*time.Minute, func(ctx context.Context) (loaded, error) {
		es, at, err := s.meta.PublicCommunities(ctx)
		return loaded{es, at}, err
	})
	return l.es, l.at, err
}

func (s *Server) forgetCommunities() {
	s.cache.m.Delete("communities")
	s.cache.m.Delete("public communities")
}

func (s *Server) registerCommunities(api huma.API) {
	const tag = "Communities"
	add(api, auth.Viewer, http.MethodGet, "/communities", "communities", "Look up what communities mean", tag, func(ctx context.Context, in *struct {
		Community []string `query:"community" required:"true" minItems:"1" maxItems:"500" doc:"Separated by commas"`
	}) (*out[list[CommunityMeaning]], error) {
		x, err := s.communityIndex(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		os := make([]CommunityMeaning, len(in.Community))
		for i, c := range in.Community {
			os[i] = CommunityMeaning{c, x.Find(c)}
		}
		return items(os), nil
	})
	add(api, auth.Viewer, http.MethodGet, "/communities/own", "own-communities", "List the communities explained here", tag, func(ctx context.Context, _ *empty) (*out[ownCommunities], error) {
		cs, err := s.meta.Communities(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		es, at, err := s.publicCommunities(ctx)
		return &out[ownCommunities]{ownCommunities{cs, len(es), at}}, s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/communities/own", "create-community", "Explain a community or a pattern of them", tag, func(ctx context.Context, in *struct{ Body CommunityInput }) (*empty, error) {
		return s.saveCommunities(ctx, 0, []CommunityInput{in.Body}, false)
	})
	add(api, auth.Operator, http.MethodPost, "/communities/own/import", "import-communities", "Add or replace many explanations by pattern, all or nothing", tag, func(ctx context.Context, in *struct {
		Body struct {
			Communities []CommunityInput `json:"communities" minItems:"1" maxItems:"10000"`
		}
	}) (*empty, error) {
		return s.saveCommunities(ctx, 0, in.Body.Communities, true)
	})
	add(api, auth.Operator, http.MethodPut, "/communities/own/{id}", "update-community", "Change an explanation", tag, func(ctx context.Context, in *struct {
		IDInput
		Body CommunityInput
	}) (*empty, error) {
		return s.saveCommunities(ctx, in.ID, []CommunityInput{in.Body}, false)
	})
	add(api, auth.Operator, http.MethodDelete, "/communities/own/{id}", "delete-community", "Delete an explanation. The public one shows again", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteCommunity(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.forgetCommunities()
		s.audit(ctx, "community.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
	add(api, auth.Operator, http.MethodPut, "/communities/public", "load-public-communities", "Replace the public list, one \"174:21000,Learned in North America\" per line. Servers can also fetch it themselves", tag, func(ctx context.Context, in *struct {
		Body struct {
			List string `json:"list" minLength:"1"`
		}
	}) (*empty, error) {
		es, err := communities.Parse(strings.NewReader(in.Body.List))
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("This does not look like a list of communities: " + err.Error() + ".")
		}
		if err := s.meta.LoadPublicCommunities(ctx, es); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.forgetCommunities()
		s.audit(ctx, "community.load-public", "", map[string]any{"entries": len(es)})
		return &empty{}, nil
	})
}

func (s *Server) saveCommunities(ctx context.Context, id int64, ins []CommunityInput, replace bool) (*empty, error) {
	cs := make([]metastore.CommunityName, len(ins))
	for i, in := range ins {
		c := metastore.CommunityName{ID: id, Pattern: strings.TrimSpace(in.Pattern), Text: strings.TrimSpace(in.Text)}
		if err := communities.Check(c.Pattern); err != nil {
			return nil, huma.Error422UnprocessableEntity("\"" + c.Pattern + "\" is not a community: " + err.Error() + ".")
		}
		if err := plainName("text", c.Text); err != nil {
			return nil, err
		}
		cs[i] = c
	}
	if err := s.meta.SaveCommunities(ctx, cs, replace); err != nil {
		if errors.Is(err, metastore.ErrConflict) {
			return nil, huma.Error409Conflict("This community is explained already.")
		}
		return nil, s.failure(ctx, err)
	}
	s.forgetCommunities()
	for i := range cs {
		s.audit(ctx, "community.save", cs[i].Pattern, map[string]any{"text": cs[i].Text})
	}
	return &empty{}, nil
}
