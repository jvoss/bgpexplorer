package collector

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the collector's Prometheus instruments.
type Metrics struct {
	peers, routes, spoolBytes, connected    prometheus.Gauge
	received, changed, lost, acked, damaged prometheus.Counter
}

// NewMetrics registers the collector's instruments.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	gauge := func(name, help string) prometheus.Gauge {
		g := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "bgpx_collector", Name: name, Help: help})
		reg.MustRegister(g)
		return g
	}
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Namespace: "bgpx_collector", Name: name, Help: help})
		reg.MustRegister(c)
		return c
	}
	return &Metrics{
		peers:      gauge("peers", "Established BGP sessions and monitored BMP RIBs."),
		routes:     gauge("routes", "Routes currently announced by all peers."),
		spoolBytes: gauge("spool_bytes", "Bytes waiting on disk for the server."),
		connected:  gauge("connected", "1 while connected to the server."),
		received:   counter("route_updates_total", "Announcements and withdrawals received."),
		changed:    counter("route_changes_total", "Updates that changed a route and were forwarded."),
		lost:       counter("routes_lost_total", "Route changes lost because the spool failed."),
		damaged:    counter("batches_damaged_total", "Spooled batches that could not be read back and were set aside."),
		acked:      counter("batches_acked_total", "Batches the server stored."),
	}
}
