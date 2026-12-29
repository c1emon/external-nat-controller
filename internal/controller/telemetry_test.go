package controller

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestTelemetryWriterLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newTelemetry()
		h := m.server("unused").Server.Handler
		scrape := func() string {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			if w.Code != 200 || strings.Contains(w.Body.String(), "private") {
				t.Fatal("unexpected scrape status or disclosure")
			}
			return w.Body.String()
		}
		c := &leaseClient{Client: fake.NewClientBuilder().Build()}
		w := &writer{Store: &Store{Namespace: "default", Reader: c, Writer: c}, metrics: m}
		if !strings.Contains(scrape(), "external_nat_writer_active 0\n") {
			t.Fatal("initial standby")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- w.Start(ctx) }()
		synctest.Wait()
		m.state.observe(&cycle{batch: Batch{Gateway: &api.NATGateway{Status: api.NATGatewayStatus{Paused: true}}}}, nil)
		m.probe(mapping.Facts{Reason: "GatewayUnknown"})
		m.probe(mapping.Facts{})
		m.applied(gateway.Receipt{Results: []gateway.Result{{Outcome: "Rejected"}, {Outcome: "Failed"}}}, nil)
		m.applied(gateway.Receipt{Results: []gateway.Result{{Outcome: "Accepted"}}}, nil)
		if data := scrape(); !strings.Contains(data, "external_nat_writer_active 1\n") || !strings.Contains(data, "external_nat_gateway_paused 1\n") {
			t.Fatal("missing writer metrics")
		}
		stale := time.Now().Add(-writerFreshness - time.Second)
		m.renewed.Store(&stale)
		if strings.Contains(scrape(), "external_nat_gateway_paused") {
			t.Fatal("stale writer exposed a snapshot")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !m.active() {
			t.Fatal("renewal did not restore role")
		}
		lease := w.lease.DeepCopy()
		if err := c.Update(ctx, lease); err != nil {
			t.Fatal(err)
		}
		if w.check(ctx) || m.active() {
			t.Fatal("lease loss not reflected")
		}
		if err := <-done; err != errSync {
			t.Fatal("expected failed term")
		}
		data := scrape()
		if strings.Contains(data, "external_nat_gateway_paused") {
			t.Fatal("former writer retained state")
		}
		for _, sample := range []string{"writer_active 0", "writer_renew_failures_total 1", "gateway_probe_failures_total 1", "gateway_submission_failures_total 1"} {
			if !strings.Contains(data, "external_nat_"+sample+"\n") {
				t.Error("missing", sample)
			}
		}
	})
}

func TestTransitionEvents(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	g := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "uid"}}
	identity(g)
	g.Status.PendingRound = "round"
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(g).WithObjects(g).Build()
	r := events.NewFakeRecorder(10)
	e := &Engine{Store: &Store{Reader: c}, Client: c, recorder: r}
	facts := &mapping.Facts{Status: gateway.Status{Protection: gateway.Protection{Incidents: []gateway.Incident{{EventID: "private-id", Reason: "private-reason"}}}}}
	closeRound := closure{uid: string(g.UID), id: g.Status.PendingRound, connection: g.Status.Connection, observed: facts}
	for range 2 {
		if err := e.finish(t.Context(), g, closeRound); err != nil {
			t.Fatal(err)
		}
	}
	a := &api.NATMapping{Status: api.NATMappingStatus{Summary: &api.MappingSummary{State: "PartialSuccess"}, Reason: "private-error"}}
	e.mappingEvents(a, api.NATMappingStatus{})
	e.mappingEvents(a, a.Status)
	prev := a.Status
	a.Status.Summary = &api.MappingSummary{State: "Ready"}
	e.mappingEvents(a, prev)
	for _, want := range []string{"GatewayPaused", "GatewayNotReady", "MappingImpaired", "MappingReady"} {
		select {
		case got := <-r.Events:
			if strings.Contains(got, "private") || !strings.Contains(got, want) {
				t.Error("incorrect event", want)
			}
		default:
			t.Error("missing", want)
		}
	}
	if len(r.Events) != 0 {
		t.Fatal("duplicate events")
	}
}
