//go:build integration

package controller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestDeleteRoundReadiness(t *testing.T) {
	for _, tc := range []struct{ name, before, after, ready, reason string }{
		{"incident", "", "", "False", "ProtectionUnknown"},
		{"retiring", `"retiring":false`, `"retiring":true`, "False", "ProtectionUnknown"},
		{"degraded", `"health":"Ready"`, `"health":"Degraded"`, "Unknown", "GatewayHealthDegraded"},
		{"recovery", "", "", "Unknown", "GatewayUnknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cleanup atomic.Bool
			e, g, a, db, p, d := interceptedFixture(t, "Independent", func(w http.ResponseWriter, req *http.Request, h http.Handler) bool {
				if !cleanup.Load() || tc.before == "" || req.URL.Path != gateway.Root+"status" && req.URL.Path != gateway.Root+"observe" {
					return false
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(rec.Code)
				_, _ = w.Write([]byte(strings.ReplaceAll(rec.Body.String(), tc.before, tc.after)))
				return true
			})
			ctx := t.Context()
			v := db[string(a.UID)].Entries[p.Mapping.MappingID]
			f, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
				return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
			})
			must(t, err)
			if tc.name == "recovery" {
				f = mapping.Facts{Reason: "GatewayUnknown"}
			}
			management(g, f)
			must(t, e.Client.Status().Update(ctx, g))
			if meta.IsStatusConditionTrue(g.Status.Conditions, "Ready") != (tc.name != "recovery") {
				t.Fatal("wrong initial readiness")
			}
			rev := g.Status.Revision
			must(t, e.Client.Delete(ctx, a))
			must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a))
			if tc.name == "incident" {
				d.Incident("one", false)
			}
			cleanup.Store(true)
			e.metrics = newTelemetry()
			n := len(d.Calls())
			after, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Mappings: []api.NATMapping{*a}}, Options{ManagedGateway: g.Name})
			must(t, err)
			must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
			ready := meta.FindStatusCondition(g.Status.Conditions, "Ready")
			if !slices.Contains(d.Calls()[n:], "apply") || after != time.Second || g.Status.PendingRound != "" {
				t.Fatal("expected one completed cleanup write round")
			}
			if ready == nil || string(ready.Status) != tc.ready || ready.Reason != tc.reason || g.Status.Reason != tc.reason ||
				ready.ObservedGeneration != g.Generation || g.Status.Revision != rev || e.metrics.state.current.Load().ready {
				t.Fatal("cleanup retained stale readiness or published unverified recovery")
			}
			if g.Status.Paused != (tc.name == "incident") || meta.IsStatusConditionTrue(g.Status.Conditions, "Paused") != g.Status.Paused ||
				g.Status.DeviceRetiring != (tc.name == "retiring") {
				t.Fatal("cleanup lost the gateway restriction")
			}
		})
	}
}

func TestRetirementRollbackDiagnostic(t *testing.T) {
	e, g, _ := emptyDevice(t)
	g.Status.DeviceRetiring = true
	must(t, e.Client.Status().Update(t.Context(), g))
	e.metrics = newTelemetry()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	for range 2 {
		drive(t, e, g)
		if !g.Status.DeviceRetiring || g.Status.Revision != "" || meta.IsStatusConditionTrue(g.Status.Conditions, "Ready") {
			t.Fatal("restored backup invalidation was lost")
		}
	}
	rec := httptest.NewRecorder()
	e.metrics.handler(true).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "external_nat_gateway_probe_failures_total 2\n") ||
		strings.Count(logs.String(), "failure=RetirementMismatch") != 1 || !strings.Contains(logs.String(), "invalidatedRead=true") {
		t.Fatal("expected one warning for the transition and one failed probe per round")
	}
}

type fallbackReader struct {
	client.Reader
	afterSave func(*api.NATGateway) error
}

func (r *fallbackReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if g, ok := obj.(*api.NATGateway); ok && r.afterSave != nil {
		return r.afterSave(g)
	}
	return nil
}

func TestManagementFallbackSchedule(t *testing.T) {
	base, g, d := emptyDevice(t)
	resource := api.GroupVersion.WithResource("natgateways").GroupResource()
	conflict := apierrors.NewConflict(resource, g.Name, errors.New("private"))
	forbidden := apierrors.NewForbidden(resource, g.Name, errors.New("private"))
	for _, tc := range []struct {
		name  string
		cause error
		read  func(*api.NATGateway) error
		want  string
	}{
		{"conflict", conflict, nil, ""},
		{"forbidden", forbidden, nil, "Kubernetes access denied"},
		{"read failed", conflict, func(*api.NATGateway) error { return forbidden }, "cannot verify controller state"},
		{"identity changed", conflict, func(g *api.NATGateway) error { g.UID = "other"; return nil }, "cannot verify controller state"},
		{"generation changed", forbidden, func(g *api.NATGateway) error { g.Generation++; return nil }, "cannot verify controller state"},
		{"run conflict", conflict, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			live := new(api.NATGateway)
			must(t, base.Reader.Get(ctx, client.ObjectKeyFromObject(g), live))
			r := &fallbackReader{Reader: base.Reader}
			injected := false
			inRun := tc.name == "run conflict"
			if inRun {
				d.Incident("one", false)
			}
			f := &faulty{Client: base.Client, beforeUpdate: func(obj *api.NATGateway) error {
				if !injected && (inRun && obj.Status.Paused || !inRun && meta.IsStatusConditionTrue(obj.Status.Conditions, "Ready")) {
					injected = true
					r.afterSave = tc.read
					return tc.cause
				}
				return nil
			}}
			e := &Engine{Store: &Store{Reader: r, Writer: base.Writer, Namespace: base.Namespace, Controller: base.Controller}, Client: f, writer: base.writer}
			after, err := e.process(ctx, Batch{Name: g.Name, Gateway: live}, Options{ManagedGateway: g.Name})
			if !injected || err == nil || tc.read != nil && !errors.Is(err, errSync) || tc.read == nil && meta.IsStatusConditionTrue(live.Status.Conditions, "Ready") {
				t.Fatal("failed to discard optimistic gateway state")
			}
			delay, normalized := schedule(after, err)
			if tc.want == "" {
				if delay != time.Second || normalized != nil {
					t.Fatal("lost conflict retry")
				}
			} else if delay != 0 || normalized == nil || normalized.Error() != tc.want {
				t.Fatal("wrong sanitized error class")
			}
		})
	}
}

func TestRoundGenerationFence(t *testing.T) {
	e, g, d := emptyDevice(t)
	ctx, admin := t.Context(), fixtureAdmin(e)
	drive(t, e, g)
	d.Incident("one", false)
	generation := g.Generation
	changed, published := false, false
	e.Client = &faulty{Client: e.Client, beforeUpdate: func(obj *api.NATGateway) error {
		if changed || obj.Status.PendingRound != "" || !obj.Status.Paused {
			return nil
		}
		// Race a read-only closure. Its first status update will conflict.
		changed = true
		var live api.NATGateway
		must(t, admin.Get(ctx, client.ObjectKeyFromObject(g), &live))
		live.Spec.CheckInterval = "17s"
		must(t, admin.Update(ctx, &live))
		return nil
	}}
	_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g}, Options{OnPlans: func(string, []mapping.Plan) { published = true }})
	if !errors.Is(err, errSync) || !changed || published {
		t.Fatal("fallback used requests resolved before the generation change")
	}
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
	if g.Generation <= generation || !g.Status.Paused || len(g.Status.Incidents) != 1 || g.Status.PendingRound != "" {
		t.Fatal("closure lost the previous generation's restriction")
	}
	for _, name := range []string{"Ready", "Paused"} {
		cond := meta.FindStatusCondition(g.Status.Conditions, name)
		if cond == nil || cond.ObservedGeneration != generation || (cond.Status == "True") != (name == "Paused") {
			t.Fatal("old observation was attributed to the new specification", name)
		}
	}

	// Recovery of a previous closure must also stop before a fresh probe.
	pending, err := e.begin(ctx, g)
	must(t, err)
	e.closing.Store(pending.id, pending)
	next := g.DeepCopy()
	next.Spec.CheckInterval = "19s"
	must(t, admin.Update(ctx, next))
	n := len(d.Calls())
	if _, err := e.poll(ctx, g, nil); !errors.Is(err, errSync) || len(d.Calls()) != n || g.Status.PendingRound != "" {
		t.Fatal("recovery sent old requests against the new generation")
	}
}

func TestRoundWriteClassification(t *testing.T) {
	e, g, d := emptyDevice(t)
	ctx, original := t.Context(), e.Client
	resource := api.GroupVersion.WithResource("natgateways").GroupResource()
	conflict := apierrors.NewConflict(resource, g.Name, errors.New("private"))
	forbidden := apierrors.NewForbidden(resource, g.Name, errors.New("private"))
	for _, tc := range []struct {
		name  string
		begin bool
		cause error
	}{
		{"begin conflict", true, conflict},
		{"begin forbidden", true, forbidden},
		{"finish forbidden", false, forbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts, n := 0, len(d.Calls())
			e.Client = &faulty{Client: original, beforeUpdate: func(obj *api.NATGateway) error {
				if (obj.Status.PendingRound != "") == tc.begin {
					attempts++
					return tc.cause
				}
				return nil
			}}
			after, err := e.process(ctx, Batch{Name: g.Name, Gateway: g}, Options{ManagedGateway: g.Name})
			must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
			if !errors.Is(err, tc.cause) || (g.Status.PendingRound == "") != tc.begin ||
				tc.begin && (attempts != 1 || len(d.Calls()) != n) || !tc.begin && (attempts != 3 || len(d.Calls()) == n) {
				t.Fatal("unexpected registration or closure result")
			}
			delay, normalized := schedule(after, err)
			if tc.cause == conflict {
				if delay != time.Second || normalized != nil {
					t.Fatal("lost conflict retry")
				}
			} else if delay != 0 || normalized == nil || normalized.Error() != "Kubernetes access denied" {
				t.Fatal("lost access denial classification")
			}
			e.Client = original
			drive(t, e, g)
			if g.Status.PendingRound != "" {
				t.Fatal("pending closure was not recoverable")
			}
		})
	}

	r := &fallbackReader{Reader: e.Reader}
	uncertain := &Engine{Store: &Store{Reader: r}, writer: e.writer, Client: &faulty{Client: original,
		beforeUpdate: func(*api.NATGateway) error { return conflict }}}
	r.afterSave = func(*api.NATGateway) error { return forbidden }
	if _, err := uncertain.begin(ctx, g); !errors.Is(err, errSync) {
		t.Fatal("classified registration without readback")
	}
	r.afterSave = nil
	pending, err := e.begin(ctx, g)
	must(t, err)
	attempts := 0
	uncertain.Client = &faulty{Client: original, beforeUpdate: func(obj *api.NATGateway) error {
		attempts++
		if attempts == 3 {
			r.afterSave = func(*api.NATGateway) error { return forbidden }
		}
		return conflict
	}}
	if err := uncertain.finish(ctx, g, pending); !errors.Is(err, errSync) || attempts != 3 {
		t.Fatal("classified closure without final readback")
	}
	r.afterSave = nil
	must(t, e.finish(ctx, g, pending))
}
