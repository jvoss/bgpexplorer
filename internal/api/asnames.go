package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/asnames"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// ASRangeInput is the editable part of a name.
type ASRangeInput struct {
	First       uint32 `json:"first" minimum:"1" doc:"The AS number, or the first one of a range"`
	Last        uint32 `json:"last,omitempty" doc:"The last one of a range. Left out, the name is for one AS"`
	Name        string `json:"name" minLength:"1" maxLength:"100"`
	Description string `json:"description,omitempty" maxLength:"500"`
	Ours        bool   `json:"ours,omitempty" doc:"One of your own networks"`
}

type rangeBody struct {
	Body ASRangeInput
}

type ownNames struct {
	Items        []metastore.ASRange `json:"items"`
	Public       int                 `json:"public" doc:"How many names the public list holds"`
	PublicLoaded *time.Time          `json:"public_loaded_at,omitempty"`
}

func (s *Server) registerASNames(api huma.API) {
	const tag = "AS names"
	add(api, auth.Viewer, http.MethodGet, "/as-names", "as-names", "Look up the names of AS numbers", tag, s.asNames)
	add(api, auth.Viewer, http.MethodGet, "/as-names/own", "own-as-names", "List the names set here, for single numbers and ranges", tag, func(ctx context.Context, _ *empty) (*out[ownNames], error) {
		rs, err := s.meta.ASRanges(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		n, loaded, err := s.meta.PublicASNames(ctx)
		return &out[ownNames]{Body: ownNames{rs, n, loaded}}, s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/as-names/own", "create-as-name", "Name an AS or a range. The narrowest range applies, before the public name", tag, func(ctx context.Context, in *rangeBody) (*empty, error) {
		return s.saveASRanges(ctx, 0, []ASRangeInput{in.Body}, false)
	})
	add(api, auth.Operator, http.MethodPost, "/as-names/own/import", "import-as-names", "Add or replace many own names by range, all or nothing", tag, func(ctx context.Context, in *struct {
		Body struct {
			Names []ASRangeInput `json:"names" minItems:"1" maxItems:"10000"`
		}
	}) (*empty, error) {
		return s.saveASRanges(ctx, 0, in.Body.Names, true)
	})
	add(api, auth.Operator, http.MethodPut, "/as-names/own/{id}", "update-as-name", "Change a name", tag, func(ctx context.Context, in *struct {
		IDInput
		rangeBody
	}) (*empty, error) {
		return s.saveASRanges(ctx, in.ID, []ASRangeInput{in.Body}, false)
	})
	add(api, auth.Operator, http.MethodDelete, "/as-names/own/{id}", "delete-as-name", "Delete a name. The public one shows again", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		if err := s.meta.DeleteASRange(ctx, in.ID); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "as-name.delete", formatID(in.ID), nil)
		return &empty{}, nil
	})
	add(api, auth.Operator, http.MethodPut, "/as-names/public", "load-public-as-names", "Replace the public list, one \"13335 CLOUDFLARENET\" per line. Servers can also fetch it themselves", tag, func(ctx context.Context, in *struct {
		Body struct {
			List string `json:"list" minLength:"1" doc:"Such as the asn.txt that RIPE NCC publishes"`
		}
	}) (*empty, error) {
		names, err := asnames.Parse(strings.NewReader(in.Body.List))
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("This does not look like a list of AS names: " + err.Error() + ".")
		}
		if err := s.meta.LoadPublicASNames(ctx, names); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "as-name.load-public", "", map[string]any{"names": len(names)})
		return &empty{}, nil
	})
}

func (s *Server) asNames(ctx context.Context, in *struct {
	ASN []uint32 `query:"asn" required:"true" minItems:"1" maxItems:"500" doc:"Separated by commas"`
}) (*out[list[metastore.ASName]], error) {
	asns := make([]int64, len(in.ASN))
	for i, n := range in.ASN {
		asns[i] = int64(n)
	}
	names, err := s.namesOf(ctx, asns)
	return items(names), s.failure(ctx, err)
}

// namesOf names AS numbers as the caller may read them.
func (s *Server) namesOf(ctx context.Context, asns []int64) ([]metastore.ASName, error) {
	names, err := s.meta.ASNames(ctx, asns)
	if err != nil {
		return nil, err
	}
	for i := range names {
		n := &names[i]
		if scoped(ctx) != nil {
			// What the operator calls others, such as customers, stays inside.
			if n.Source == "own" && !n.Ours {
				if n.Name, n.Source = n.Public, "public"; n.Name == "" {
					n.Source = "none"
				}
			}
			n.Description, n.Public = "", ""
		}
		if n.Name == "" {
			if n.Name = asnames.Reserved(uint32(n.ASN)); n.Name != "" { //nolint:gosec // came in as uint32
				n.Source = "reserved"
			}
		}
	}
	return names, nil
}

func (s *Server) saveASRanges(ctx context.Context, id int64, ins []ASRangeInput, replace bool) (*empty, error) {
	rs := make([]metastore.ASRange, len(ins))
	for i, in := range ins {
		r := metastore.ASRange{ID: id, First: int64(in.First), Last: int64(in.Last), Name: strings.TrimSpace(in.Name), Description: strings.TrimSpace(in.Description), Ours: in.Ours}
		if r.Last == 0 {
			r.Last = r.First
		}
		if r.Last < r.First {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("The range from AS%d to AS%d is the wrong way around.", r.First, r.Last))
		}
		if err := plainName("name", r.Name); err != nil {
			return nil, err
		}
		rs[i] = r
	}
	if err := s.meta.SaveASRanges(ctx, rs, replace); err != nil {
		if errors.Is(err, metastore.ErrConflict) {
			return nil, huma.Error409Conflict("This AS or range has a name already.")
		}
		return nil, s.failure(ctx, err)
	}
	for i := range rs {
		s.audit(ctx, "as-name.save", rs[i].Name, map[string]any{"first": rs[i].First, "last": rs[i].Last})
	}
	return &empty{}, nil
}
