package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jvoss/bgpexplorer/internal/live"
)

const (
	probeEvery   = 5 * time.Second
	probeTimeout = 3 * time.Second
)

// Health knows which database answers. Requests that need a database which
// does not are refused at once instead of waiting for it, and everything else
// goes on working.
type Health struct {
	routes, meta dependency
}

type dependency struct {
	down atomic.Bool
	ping func(context.Context) error
}

// NewHealth returns a health check that assumes the best until Run is called.
func NewHealth(routes, meta func(context.Context) error) *Health {
	h := &Health{}
	h.routes.ping, h.meta.ping = routes, meta
	return h
}

// Run probes both databases until the context ends.
func (h *Health) Run(ctx context.Context, hub *live.Hub, reg prometheus.Registerer, log *slog.Logger) {
	up := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "bgpx_dependency_up", Help: "1 while a database answers."}, []string{"name"})
	_ = reg.Register(up) // Already there when this starts again.
	watch := func(name string, d *dependency) {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		err := d.ping(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		value := 1.0
		if err != nil {
			value = 0
		}
		up.WithLabelValues(name).Set(value)
		if d.down.Swap(err != nil) != (err != nil) {
			log.Warn("a database changed state", "database", name, "up", err == nil, "error", err)
			hub.Announce(live.Health)
		}
	}
	t := time.NewTicker(probeEvery)
	defer t.Stop()
	for {
		watch("clickhouse", &h.routes)
		watch("postgres", &h.meta)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (h *Health) routesDown() bool { return h != nil && h.routes.down.Load() }
func (h *Health) metaDown() bool   { return h != nil && h.meta.down.Load() }

// needRoutes lists the operations that are nothing without the route database.
var needRoutes = map[string]bool{
	"search-routes": true, "count-routes": true, "lookup": true, "route-detail": true, "router-views": true, "router-view": true, "compare-routers": true,
	"search-destinations": true, "route-history": true, "events": true, "diff": true, "churn": true, "table-sizes": true,
	"distribution": true, "flapping": true, "get-vrf": true, "route-targets": true,
}

const (
	msgRoutesDown = "The route database is not answering. Collectors keep what they record until it is back."
	msgMetaDown   = "The server's database is not answering. Try again in a moment."
)

func (h *Health) refuse(operation string) string {
	switch {
	case h.metaDown():
		return msgMetaDown
	case needRoutes[operation] && h.routesDown():
		return msgRoutesDown
	}
	return ""
}
