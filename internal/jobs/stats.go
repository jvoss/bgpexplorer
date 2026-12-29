package jobs

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/summary"
)

// Stats describes the whole network for Prometheus. Labels come from short
// fixed lists or from the collectors, never from routes, prefixes, routers or
// AS numbers: those would make millions of series. Such questions belong to
// the API.
type Stats struct {
	leader, vrfs, roas, historyBytes, historyEvents, historyOldest prometheus.Gauge
	routes, destinations, sessions, collectors, connected, open    *prometheus.GaugeVec
	mismatches                                                     prometheus.Counter
}

// NewStats registers the gauges.
func NewStats(reg prometheus.Registerer) *Stats {
	one := func(name, help string) prometheus.Gauge {
		g := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "bgpx", Name: name, Help: help})
		reg.MustRegister(g)
		return g
	}
	many := func(name, help string, labels ...string) *prometheus.GaugeVec {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: "bgpx", Name: name, Help: help}, labels)
		reg.MustRegister(g)
		return g
	}
	mismatches := prometheus.NewCounter(prometheus.CounterOpts{Namespace: "bgpx", Name: "table_mismatches_total",
		Help: "Tables that went on after a short break and did not have the routes that the collector has."})
	reg.MustRegister(mismatches)
	return &Stats{
		mismatches:    mismatches,
		leader:        one("leader", "1 in the replica that runs the periodic jobs. Only that one reports the network."),
		vrfs:          one("vrfs", "VRFs in the catalog."),
		roas:          one("rpki_roas", "Route origin authorizations loaded."),
		historyBytes:  one("history_bytes", "Disk space that route history takes."),
		historyEvents: one("history_events", "Route changes on record."),
		historyOldest: one("history_oldest_timestamp_seconds", "Time of the oldest change on record."),
		routes:        many("routes", "Live paths, each counted once.", "family"),
		destinations:  many("destinations", "Live destinations.", "family"),
		sessions:      many("sessions", "BGP sessions and monitored BMP tables.", "collector", "state"),
		collectors:    many("collectors", "Collectors by state.", "state"),
		connected:     many("collector_connected", "1 while a collector is connected.", "collector"),
		open:          many("open_anomalies", "Anomalies that nobody has dealt with.", "severity"),
	}
}

func (s *Stats) clear() {
	s.leader.Set(0)
	for _, v := range []*prometheus.GaugeVec{s.routes, s.destinations, s.sessions, s.collectors, s.connected, s.open} {
		v.Reset()
	}
}

// measure refreshes the gauges. What one database holds stays current while
// the other is down.
func (r *Runner) measure(ctx context.Context, _ time.Time) error {
	s := r.Stats
	s.leader.Set(1)
	ps, err := r.Meta.Peers(ctx)
	if err != nil {
		return err
	}
	cs, err := r.Meta.Collectors(ctx)
	if err != nil {
		return err
	}
	as, err := r.Meta.OpenAnomalies(ctx)
	if err != nil {
		return err
	}
	vrfs, err := r.Meta.CountVRFs(ctx, "")
	if err != nil {
		return err
	}
	s.vrfs.Set(float64(vrfs))
	s.sessions.Reset() // A removed collector must not linger.
	s.connected.Reset()
	s.collectors.Reset()
	states := map[bool]string{true: "up", false: "down"}
	for i := range cs {
		if cs[i].Revoked {
			continue
		}
		s.collectors.WithLabelValues(states[cs[i].Connected]).Inc()
		s.connected.WithLabelValues(cs[i].ID).Set(0)
		if cs[i].Connected {
			s.connected.WithLabelValues(cs[i].ID).Set(1)
		}
		for _, state := range states {
			s.sessions.WithLabelValues(cs[i].ID, state).Set(0)
		}
	}
	for i := range ps {
		s.sessions.WithLabelValues(ps[i].Collector, states[ps[i].Up]).Inc()
	}
	for _, severity := range []string{"info", "warning", "critical"} {
		s.open.WithLabelValues(severity).Set(0)
	}
	for _, a := range as {
		s.open.WithLabelValues(a.Severity).Set(float64(a.Count))
	}
	if r.Detector != nil {
		n, _ := r.Detector.ROAs()
		s.roas.Set(float64(n))
	}

	fs, err := summary.Read(ctx, r.Routes, summary.Sizes, func(ctx context.Context) ([]routestore.FamilyCount, error) {
		vs, err := r.standbys(ctx)
		if err != nil {
			return nil, err
		}
		return r.Routes.Families(ctx, vs)
	})
	if err != nil {
		return err
	}
	c, err := r.Routes.Coverage(ctx)
	if err != nil {
		return err
	}
	s.routes.Reset()
	s.destinations.Reset()
	for _, f := range fs.Value {
		s.routes.WithLabelValues(f.Family).Set(float64(f.Paths))
		s.destinations.WithLabelValues(f.Family).Set(float64(f.Destinations))
	}
	s.historyBytes.Set(float64(c.Bytes))
	s.historyEvents.Set(float64(c.Events))
	if c.Events > 0 {
		s.historyOldest.Set(float64(c.Oldest.Unix()))
	}
	return nil
}
