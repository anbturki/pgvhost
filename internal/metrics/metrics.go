// Package metrics counts what the router does, for Prometheus.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/anbturki/pgvhost/internal/router"
)

const (
	namespace     = "pgvhost"
	labelRoute    = "route"
	labelSQLState = "sqlstate"
	labelResult   = "result"

	reloadLoaded  = "loaded"
	reloadRefused = "refused"
)

type Metrics struct {
	registry        *prometheus.Registry
	connections     prometheus.Counter
	turnedAway      prometheus.Counter
	sessions        *prometheus.GaugeVec
	sessionsTotal   *prometheus.CounterVec
	refusals        *prometheus.CounterVec
	cancels         *prometheus.CounterVec
	upstreamConnect *prometheus.HistogramVec
	reloads         *prometheus.CounterVec
}

var _ router.Observer = (*Metrics)(nil)

func New() *Metrics {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	factory := promauto.With(registry)
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return factory.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help}, labels)
	}
	return &Metrics{
		registry:      registry,
		connections:   factory.NewCounter(prometheus.CounterOpts{Namespace: namespace, Name: "connections_total", Help: "Connections accepted, cancel requests included."}),
		turnedAway:    factory.NewCounter(prometheus.CounterOpts{Namespace: namespace, Name: "connections_turned_away_total", Help: "Connections closed at once, as too many were open."}),
		sessions:      factory.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Name: "sessions", Help: "Sessions open now."}, []string{labelRoute}),
		sessionsTotal: counter("sessions_total", "Sessions opened.", labelRoute),
		refusals:      counter("refusals_total", "Clients the router refused.", labelSQLState),
		cancels:       counter("cancels_total", "Cancel requests: forwarded, unknown (no such session) or failed.", labelResult),
		upstreamConnect: factory.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "upstream_connect_seconds", Help: "Time to connect to the database, its TLS included.",
			Buckets: prometheus.DefBuckets,
		}, []string{labelRoute}),
		reloads: counter("config_reloads_total", "Changed configurations: loaded or refused.", labelResult),
	}
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func (m *Metrics) Accepted() { m.connections.Inc() }

func (m *Metrics) TurnedAway() { m.turnedAway.Inc() }

func (m *Metrics) SessionOpened(route string) {
	m.sessions.WithLabelValues(route).Inc()
	m.sessionsTotal.WithLabelValues(route).Inc()
}

func (m *Metrics) SessionClosed(route string) { m.sessions.WithLabelValues(route).Dec() }

func (m *Metrics) Refused(sqlState string) { m.refusals.WithLabelValues(sqlState).Inc() }

func (m *Metrics) Cancelled(result router.CancelResult) {
	m.cancels.WithLabelValues(string(result)).Inc()
}

func (m *Metrics) UpstreamConnected(route string, took time.Duration) {
	m.upstreamConnect.WithLabelValues(route).Observe(took.Seconds())
}

func (m *Metrics) Reloaded(ok bool) {
	result := reloadRefused
	if ok {
		result = reloadLoaded
	}
	m.reloads.WithLabelValues(result).Inc()
}
