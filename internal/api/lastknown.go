package api

import (
	"context"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// away tells which sessions were down at a time while their routes may have
// stayed, and since when.
type away map[routestore.View]time.Time

func (s *Server) away(ctx context.Context, at time.Time) (away, error) {
	ds, err := s.meta.KeptAt(ctx, at)
	if err != nil {
		return nil, err
	}
	out := make(away, len(ds))
	for _, d := range ds {
		out[routestore.View(d.Copy)] = d.Since
	}
	return out, nil
}

// mark says so on the routes of these sessions.
func (a away) mark(rs []routestore.Route) {
	for i := range rs {
		if t, ok := a[routestore.View{Collector: rs[i].Collector, PeerID: rs[i].PeerID}]; ok {
			rs[i].LastKnownSince = &t
		}
	}
}

func (a away) views() []routestore.View {
	out := make([]routestore.View, 0, len(a))
	for v := range a {
		out = append(out, v)
	}
	return out
}

// markAll says so on destinations of which nothing else is known, as of the end
// of the last session.
func (a away) markAll(ds []routestore.DestinationSummary) {
	for i := range ds {
		var last time.Time
		for _, x := range ds[i].Away {
			collector, peer, _ := strings.Cut(x, "\n")
			if t := a[routestore.View{Collector: collector, PeerID: peer}]; t.After(last) {
				last = t
			}
		}
		if !last.IsZero() {
			ds[i].LastKnownSince = &last
		}
	}
}

// marked is Routes with these marks.
func (s *Server) marked(ctx context.Context, f *routestore.Filter, cursor string, limit int) ([]routestore.Route, string, error) {
	a, err := s.away(ctx, f.At)
	if err != nil {
		return nil, "", err
	}
	rs, next, err := s.routes.Routes(ctx, f, cursor, limit)
	a.mark(rs)
	return rs, next, err
}
