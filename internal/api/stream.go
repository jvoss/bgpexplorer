package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

const (
	streamID  = "stream"
	streamURL = "/api/v1/stream"
	// Pages reconnect by themselves, which checks their session again.
	streamLife  = 10 * time.Minute
	streamPause = time.Second      // At most one message in this time.
	vaguePause  = 30 * time.Second // For those who may not know what changed.
	streamBeat  = 20 * time.Second
	writeWait   = 10 * time.Second
	maxStreams  = 50 // Per principal. A wall of screens may share an account.
)

type streamIn struct {
	Watch string `query:"watch" maxLength:"400" doc:"Address, prefix or NLRI to report on in watched"`
}

func (s *Server) registerStream(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: streamID, Method: http.MethodGet, Path: streamURL, Tags: []string{"Routes"},
		Summary: "Follow changes as server-sent events",
		Description: "Requires the viewer role. Each event says what kind of thing changed, so that clients fetch again only when there is something new. " +
			"The server ends a stream after ten minutes; connect again to continue.",
		Metadata: map[string]any{roleKey: auth.Viewer},
		Security: []map[string][]string{{"key": {}}, {"session": {}}},
		Errors:   []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests},
		Responses: map[string]*huma.Response{"200": {Description: "A stream of changes", Content: map[string]*huma.MediaType{
			"text/event-stream": {Schema: api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[live.Update](), true, "Update")},
		}}},
	}, s.stream)
}

func (s *Server) stream(_ context.Context, in *streamIn) (*huma.StreamResponse, error) {
	return &huma.StreamResponse{Body: func(c huma.Context) {
		_, w := humago.Unwrap(c)
		c.SetHeader("Content-Type", "text/event-stream")
		c.SetHeader("X-Accel-Buffering", "no") // nginx would hold events back.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Time{})
		send := func(text string) bool {
			_ = rc.SetWriteDeadline(time.Now().Add(writeWait))
			if _, err := fmt.Fprint(w, text); err != nil {
				return false
			}
			return rc.Flush() == nil
		}
		ctx, cancel := context.WithTimeout(c.Context(), streamLife)
		defer cancel()
		sub, stop := s.hub.Subscribe(in.Watch)
		defer stop()
		pause := streamPause
		if v := scoped(c.Context()); v != nil {
			p, err := netip.ParsePrefix(in.Watch)
			if a, bad := netip.ParseAddr(in.Watch); bad == nil {
				p, err = netip.PrefixFrom(a, a.BitLen()), nil
			}
			f := routestore.Filter{}
			confine(c.Context(), &f)
			open := err == nil && f.Scope.Allows(p.Masked())
			if sub.Limit(open); !open {
				pause = vaguePause
			}
		}
		if !send("retry: 2000\n: connected\n\n") {
			return
		}
		beat := time.NewTicker(streamBeat)
		defer beat.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.closing:
				return
			case <-beat.C:
				if !send("event: beat\ndata: {}\n\n") {
					return
				}
			case <-sub.Ready():
				b, err := json.Marshal(sub.Take())
				if err != nil || !send("event: change\ndata: "+string(b)+"\n\n") {
					return
				}
				select {
				case <-ctx.Done():
				case <-s.closing:
				case <-time.After(pause):
				}
			}
		}
	}}, nil
}
