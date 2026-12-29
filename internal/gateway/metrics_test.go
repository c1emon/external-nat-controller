package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestRequestMetrics(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	var sent atomic.Int32
	cfg, auth := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch sent.Add(1) {
		case 1:
			fmt.Fprint(w, caps)
		case 2:
			fmt.Fprint(w, "malformed-private-response")
		case 3:
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(503)
			fmt.Fprint(w, `{"apiVersion":"v1","revision":"1","error":{"code":"private-error","retryScope":"Write"}}`)
		case 4:
			w.WriteHeader(401)
		default:
			t.Error("unexpected request")
		}
	})
	cfg.Metrics = NewMetrics(reg)
	c := connect(t, cfg, auth)
	ctx := t.Context()
	c.BeforeSend = func(context.Context) bool { return false }
	if _, err := c.Capabilities(WithRetry(ctx)); err != ErrBlocked {
		t.Fatal("lease fence")
	}
	c.BeforeSend = nil
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(WithRetry(ctx)); err != ErrProtocol {
		t.Fatal("invalid response")
	}
	if _, err := c.Status(ctx); err == nil || c.Backoff().Write.IsZero() {
		t.Fatal("missing write backoff")
	}
	if _, err := c.Apply(ctx, create()); err != ErrBlocked {
		t.Fatal("write gate")
	}
	if _, err := c.Status(ctx); err == nil {
		t.Fatal("expected auth failure")
	}
	if _, err := c.Observe(ctx); err != ErrBlocked {
		t.Fatal("lost authorization")
	}
	cfg.TLSServerName, auth.TLSServerName = "invalid.test", "invalid.test"
	if _, err := connect(t, cfg, auth).Capabilities(ctx); !errors.Is(err, ErrTransport) {
		t.Fatal("expected TLS failure")
	}
	want := map[string]uint64{
		"request_duration_seconds capabilities success":   1,
		"request_duration_seconds capabilities transport": 1,
		"request_duration_seconds observe protocol":       1,
		"request_duration_seconds status http":            1,
		"request_duration_seconds status auth":            1,
		"retries_total observe protocol":                  1,
		"backoffs_total status write":                     1,
	}
	checkAttemptCounts(t, reg, want)
}

func TestRequestMetricClasses(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	now := time.Now()
	for _, err := range []error{
		errors.Join(ErrTransport, context.Canceled),
		errors.Join(ErrTransport, context.DeadlineExceeded),
		&HTTPError{Status: 403, Code: "LocalDenied", Retry: Backoff{All: now.Add(time.Second)}},
	} {
		m.record(t.Context(), "private-operation", err, time.Millisecond, now)
	}
	checkAttemptCounts(t, reg, map[string]uint64{
		"request_duration_seconds other canceled": 1,
		"request_duration_seconds other timeout":  1,
		"request_duration_seconds other denied":   1,
		"backoffs_total other all":                1,
	})
}

func checkAttemptCounts(t *testing.T, reg *prometheus.Registry, want map[string]uint64) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]uint64)
	for _, f := range families {
		for _, metric := range f.Metric {
			if len(metric.Label) != 2 || metric.Label[0].GetName() != "operation" {
				t.Fatal("unexpected labels")
			}
			scope := "result"
			if f.GetName() == "external_nat_gateway_backoffs_total" {
				scope = "scope"
			}
			if metric.Label[1].GetName() != scope {
				t.Fatal("unexpected label")
			}
			key := f.GetName() + " " + metric.Label[0].GetValue() + " " + metric.Label[1].GetValue()
			got[key] = metric.GetHistogram().GetSampleCount() + uint64(metric.GetCounter().GetValue())
		}
	}
	expected := make(map[string]uint64)
	for k, n := range want {
		expected["external_nat_gateway_"+k] = n
	}
	if !maps.Equal(got, expected) {
		t.Errorf("unexpected attempt metrics %v", got)
	}
}
