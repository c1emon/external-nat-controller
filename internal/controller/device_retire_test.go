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
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type retirementDevice struct {
	*gatewaytest.Device
	retiring     atomic.Bool
	stopOnStatus atomic.Pointer[string]
	remaining    atomic.Uint64
}

func setupRetirementDevice(t *testing.T, c client.Client) (*api.NATGateway, *retirementDevice) {
	t.Helper()
	d := &retirementDevice{Device: gatewaytest.New()}
	config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == gateway.Root+"status" {
			if id := d.stopOnStatus.Swap(nil); id != nil {
				if !d.Stop(*id) {
					t.Error("missing active declaration")
				}
				d.retiring.Store(true)
			}
		}
		if !d.retiring.Load() || (r.URL.Path != gateway.Root+"status" && r.URL.Path != gateway.Root+"observe") {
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
			v.Usage = gateway.Usage{Mappings: new(d.remaining.Load()), Endpoints: new(uint64)}
		case *gateway.Observation:
			v.Protection.Retiring = new(true)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Errorf("encode %s fixture: %v", r.URL.Path, err)
		}
	}))
	return setupDevice(t, c, config, auth), d
}

func TestDeviceRetirement(t *testing.T) {
	cfg, c := localAPIAt(t, "", false)
	seedSnapshot(t, c, false)
	ctx := t.Context()
	cfg.QPS, cfg.Burst = 200, 200
	startLabManager(t, cfg, fixtureManagerConfig(t, cfg, false), Options{Namespace: "default", Controller: fixtureController, ManagedGateway: "edge"})
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}}))
	g, d := setupRetirementDevice(t, c)
	g.Spec.CheckInterval = "1s"
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "waiting", Namespace: "default"},
		Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "missing"},
			Mappings: []api.MappingGroup{{IPs: []api.Name{"192.0.2.1"}, Protocols: []api.Protocol{"TCP"}}}}}
	must(t, c.Create(ctx, app))
	must(t, c.Create(ctx, g))
	refresh := func() bool { return c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil }
	eventually(t, "registered gateway", func() bool { return refresh() && len(g.Status.FreezeControls) > 0 && hasNATFinalizer(g) })
	d.retiring.Store(true)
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

func TestDeviceRetirementAcrossRevisions(t *testing.T) {
	e := fixtureEngine(t, "Independent")
	c, ctx := fixtureAdmin(e), t.Context()
	g, d := setupRetirementDevice(t, c)
	must(t, c.Create(ctx, g))
	must(t, e.mark(ctx, g, true))
	identity(g)
	g.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, g))
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	must(t, c.Status().Update(ctx, svc))
	port := intstr.FromInt(8443)
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "active", Namespace: "default"},
		Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
	must(t, c.Create(ctx, app))
	step := func() {
		t.Helper()
		var actions api.NATGatewayActionList
		var apps api.NATMappingList
		must(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
		must(t, c.List(ctx, &actions))
		must(t, c.List(ctx, &apps))
		_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Actions: actions.Items, Mappings: apps.Items}, Options{writeGateway: g.Name})
		must(t, err)
	}
	eventually(t, "verified mapping", func() bool {
		step()
		must(t, c.Get(ctx, client.ObjectKeyFromObject(app), app))
		m := app.Status.Mappings
		return len(m) == 1 && len(m[0].Endpoints) == 1 && m[0].Endpoints[0].RuntimeVerified == "True"
	})
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "freeze"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "Freeze", ConfirmationID: api.ActionID(g.Status.FreezeControls[0].ConfirmationID)}}))
	step()
	if !slices.Contains(g.Status.Frozen, "*") {
		t.Fatal("gateway not frozen")
	}
	id := app.Status.Mappings[0].MappingID
	entry := func() *responsibility {
		t.Helper()
		db, err := e.recover(ctx)
		must(t, err)
		r := db[string(app.UID)]
		if r == nil || r.Entries[id] == nil || !r.Entries[id].RiskUnknown || g.Status.Retired {
			t.Fatal("lost protection before retirement evidence")
		}
		return r.Entries[id]
	}
	// Stop the verified mapping between capabilities and status.
	d.remaining.Store(1)
	d.stopOnStatus.Store(&id)
	step()
	entry()
	if !g.Status.DeviceRetiring || g.Status.Revision != "" {
		t.Fatal("retirement not retained on the first, mismatched read")
	}
	// A restored backup can report an active device at the same revision.
	d.retiring.Store(false)
	step()
	entry()
	if !g.Status.DeviceRetiring || !locked(g.Status) || g.Status.Revision != "" {
		t.Fatal("accepted a return to active protection")
	}
	d.retiring.Store(true)
	step()
	if !g.Status.DeviceRetiring || entry().Withdrawn {
		t.Fatal("expected retained declaration")
	}
	must(t, c.Delete(ctx, app))
	step()
	step()
	if !entry().Withdrawn {
		t.Fatal("Delete not confirmed")
	}
	// The declaration is gone, but status must corroborate zero usage.
	d.remaining.Store(0)
	eventually(t, "journal drained and gateway retired", func() bool {
		step()
		return g.Status.Retired && g.Status.DeviceRetiring && errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(app), app))
	})
}
