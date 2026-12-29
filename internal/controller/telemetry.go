package controller

import (
	"net/http"
	"sync/atomic"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// One manager owns one writer term and one selected gateway. Never register
// with the shared runtime registry: it includes unrelated, dynamic labels.
type telemetry struct {
	requests                                                        *gateway.Metrics
	state                                                           *stateMetrics
	registry, current                                               *prometheus.Registry
	renewed                                                         atomic.Pointer[time.Time]
	renewFailures, probeFailures, submitFailures, reconcileFailures prometheus.Counter
}

func newTelemetry() *telemetry {
	r := prometheus.NewRegistry()
	current := prometheus.NewRegistry()
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Name: "external_nat_" + name, Help: help})
		r.MustRegister(c)
		return c
	}
	m := &telemetry{registry: r, current: current, requests: gateway.NewMetrics(r), state: newStateMetrics(current),
		renewFailures:     counter("writer_renew_failures_total", "Lease checks or renewals that terminated the writer term."),
		probeFailures:     counter("gateway_probe_failures_total", "Incomplete gateway probes, including incomplete protection or health."),
		submitFailures:    counter("gateway_submission_failures_total", "Apply or resume calls with an error, failed, rejected or unknown result."),
		reconcileFailures: counter("reconcile_failures_total", "Selected gateway reconciliations that returned an error.")}
	return m
}

func (m *telemetry) active() bool {
	t := m.renewed.Load()
	return t != nil && time.Since(*t) <= writerFreshness
}

// Take one role decision per scrape. A standby exports its own counters, but
// never the old leader's gateway gauges. Scraping does not take the Lease lock.
func (m *telemetry) handler(active bool) http.Handler {
	role := prometheus.NewRegistry()
	gauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "external_nat_writer_active", Help: "This instance holds a locally fresh writer Lease."})
	role.MustRegister(gauge)
	registries := prometheus.Gatherers{m.registry, role}
	if active {
		gauge.Set(1)
		registries = append(registries, m.current)
	}
	return promhttp.HandlerFor(registries, promhttp.HandlerOpts{})
}

func (m *telemetry) server(addr string) *manager.Server {
	mux := http.NewServeMux()
	leader, standby := m.handler(true), m.handler(false)
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if m.active() {
			leader.ServeHTTP(w, r)
		} else {
			standby.ServeHTTP(w, r)
		}
	})
	timeout := 5 * time.Second
	return &manager.Server{Name: "external-nat-metrics", ShutdownTimeout: &timeout, Server: &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: timeout, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}}
}

func (m *telemetry) probe(f mapping.Facts) {
	if m == nil {
		return
	}
	switch f.Reason {
	case "GatewayUnknown", "ProtectionUnknown", "GatewayHealthUnknown", "GatewayHealthDegraded":
		m.probeFailures.Inc()
	default:
		if f.Failed || f.InvalidatedRead {
			m.probeFailures.Inc()
		}
	}
}

func (m *telemetry) applied(out gateway.Receipt, err error) {
	if m == nil {
		return
	}
	failed := err != nil
	for _, v := range out.Results {
		switch v.Outcome {
		case "Rejected", "Unknown", "Failed":
			failed = true
		}
	}
	if failed {
		m.submitFailures.Inc()
	}
}

func (m *telemetry) endTerm(lost bool) {
	if m == nil || m.renewed.Swap(nil) == nil {
		return
	}
	if lost {
		m.renewFailures.Inc()
	}
}
