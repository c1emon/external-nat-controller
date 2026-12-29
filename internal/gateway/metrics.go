package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics is shared by all gateway clients in one process.
type Metrics struct {
	duration          *prometheus.HistogramVec
	retries, backoffs *prometheus.CounterVec
}

func NewMetrics(r prometheus.Registerer) *Metrics {
	labels := []string{"operation", "result"}
	m := &Metrics{
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "external_nat_gateway_request_duration_seconds",
			Help:    "Gateway HTTP attempt duration through response validation. Success includes valid business rejections.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 15, 30, 60},
		}, labels),
		retries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "external_nat_gateway_retries_total",
			Help: "Explicit retry attempts sent to a gateway within a reconciliation.",
		}, labels),
		backoffs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "external_nat_gateway_backoffs_total",
			Help: "Gateway error responses specifying a future Retry-After deadline.",
		}, []string{"operation", "scope"}),
	}
	r.MustRegister(m.duration, m.retries, m.backoffs)
	return m
}

type retryKey struct{}

// WithRetry marks an explicit retry for metrics only. It never initiates a request.
func WithRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryKey{}, true)
}

func (m *Metrics) record(ctx context.Context, op string, err error, elapsed time.Duration, now time.Time) {
	if !one(op, "capabilities", "status", "interfaces", "observe", "check", "apply", "resume") {
		op = "other"
	}
	result := "success"
	if e, ok := err.(*HTTPError); ok {
		switch {
		case e.Status == http.StatusForbidden && e.Code == "LocalDenied":
			result = "denied"
		case e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden:
			result = "auth"
		default:
			result = "http"
		}
		if e.Retry.Write.After(now) {
			m.backoffs.WithLabelValues(op, "write").Inc()
		} else if e.Retry.All.After(now) {
			m.backoffs.WithLabelValues(op, "all").Inc()
		}
	} else if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			result = "canceled"
		case errors.Is(err, context.DeadlineExceeded):
			result = "timeout"
		case errors.Is(err, ErrTransport):
			result = "transport"
		default:
			result = "protocol"
		}
	}
	m.duration.WithLabelValues(op, result).Observe(elapsed.Seconds())
	if ctx.Value(retryKey{}) == true {
		m.retries.WithLabelValues(op, result).Inc()
	}
}
