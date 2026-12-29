//go:build integration

package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	core "k8s.io/api/core/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestDeviceRetirement(t *testing.T) {
	cfg, c := localAPIAt(t, "", false)
	seedSnapshot(t, c, false)
	ctx := t.Context()
	cfg.QPS, cfg.Burst = 200, 200
	startLabManager(t, cfg, fixtureManagerConfig(t, cfg, false), Options{Namespace: "default", Controller: fixtureController, ManagedGateway: "edge"})
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}}))
	d := gatewaytest.New()
	var retiring atomic.Bool
	config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !retiring.Load() || (r.URL.Path != gateway.Root+"status" && r.URL.Path != gateway.Root+"observe") {
			d.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		d.ServeHTTP(rec, r)
		var reply any = &gateway.Observation{}
		if r.URL.Path == gateway.Root+"status" {
			reply = &gateway.Status{}
		}
		if err := json.NewDecoder(rec.Body).Decode(reply); err != nil {
			t.Errorf("decode %s fixture: %v", r.URL.Path, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		switch v := reply.(type) {
		case *gateway.Status:
			v.Protection.Retiring = new(true)
			v.Usage = gateway.Usage{Mappings: new(uint64), Endpoints: new(uint64)}
		case *gateway.Observation:
			v.Protection.Retiring = new(true)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Errorf("encode %s fixture: %v", r.URL.Path, err)
		}
	}))
	g := setupDevice(t, c, config, auth)
	g.Spec.CheckInterval = "1s"
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "waiting", Namespace: "default"},
		Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "missing"},
			Mappings: []api.MappingGroup{{IPs: []api.Name{"192.0.2.1"}, Protocols: []api.Protocol{"TCP"}}}}}
	must(t, c.Create(ctx, app))
	must(t, c.Create(ctx, g))
	refresh := func() bool { return c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil }
	eventually(t, "registered gateway", func() bool { return refresh() && len(g.Status.FreezeControls) > 0 && hasNATFinalizer(g) })
	retiring.Store(true)
	eventually(t, "device retirement lock", func() bool { return refresh() && g.Status.DeviceRetiring })
	blocked := func() {
		t.Helper()
		if g.Status.Retired || !errors.IsForbidden(c.Delete(ctx, g, client.DryRunAll)) {
			t.Fatal("expected gateway deletion denied")
		}
	}
	blocked()
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "freeze"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "Freeze", ConfirmationID: api.ActionID(g.Status.FreezeControls[0].ConfirmationID)}}))
	eventually(t, "whole gateway frozen", func() bool { return refresh() && slices.Contains(g.Status.Frozen, "*") && g.Status.PendingAction == "" })
	// Wait for an entire fresh round before asserting a negative result.
	checkLocked := func() {
		t.Helper()
		n := len(d.Calls())
		eventually(t, "two more observations", func() bool {
			count := 0
			for _, call := range d.Calls()[n:] {
				if call == "observe" {
					count++
				}
			}
			return count >= 2 && refresh()
		})
		blocked()
	}
	checkLocked() // Even a missing Service can protect a gateway reference.
	d.Partial(true)
	must(t, c.Delete(ctx, app))
	eventually(t, "reference removed", func() bool { return errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(app), app)) })
	checkLocked()
	d.Partial(false)
	eventually(t, "retired after complete evidence", func() bool { return refresh() && g.Status.Retired && g.Status.DeviceRetiring && !g.Status.Paused })
	must(t, c.Delete(ctx, g))
	eventually(t, "gateway finalizer released", func() bool { return errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(g), g)) })
}
