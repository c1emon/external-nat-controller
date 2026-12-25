//go:build integration

package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"slices"
	"sync"
	"testing"
	"time"
)

type history struct {
	mu    sync.Mutex
	old   []mapping.Prior
	plans []mapping.Plan
}

func (h *history) Prior(string) []mapping.Prior {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.old)
}
func (h *history) CanReplace(Snapshot) bool { return len(h.Prior("")) == 0 }
func (h *history) record(n string, p []mapping.Plan) {
	if n == "edge" {
		h.mu.Lock()
		h.plans = p
		h.mu.Unlock()
	}
}
func (h *history) find(action string) (mapping.Plan, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.plans {
		if p.Action == action {
			return p, true
		}
	}
	return mapping.Plan{}, false
}
func eventually(t *testing.T, label string, fn func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); {
		if fn() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal(label)
}
func TestFlow(t *testing.T) {
	cfg, c := localAPI(t)
	ctx := t.Context()
	cfg.QPS = 100
	cfg.Burst = 200
	d := gatewaytest.New()
	config, auth := gatewaytest.TLS(t, d)
	g := setupDevice(t, c, config, auth)
	h := new(history)
	var opts envtest.WebhookInstallOptions
	w := install(t, &opts)
	m, err := NewManager(cfg, "default", "0", w)
	must(t, err)
	must(t, Wire(m, Options{Namespace: "default", History: h, OnPlans: h.record}))
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- m.Start(run) }()
	defer func() {
		cancel()
		must(t, <-done)
		for _, p := range d.Calls() {
			if p == "apply" || p == "resume" {
				t.Error(p)
			}
		}
	}()
	must(t, opts.Install(cfg))
	eventually(t, "webhook", func() bool { return w.StartedChecker()(nil) == nil })
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": "defaultFamilies: [IPv4]\nvipReservation: {default: Cooperative}"}}))
	eventually(t, "policy without gateways", func() bool {
		return c.Get(ctx, client.ObjectKey{Namespace: "default", Name: SnapshotName}, &core.ConfigMap{}) == nil
	})
	ext := intstr.FromInt(8443)
	app := func(n string) *api.NATMapping {
		return &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: n, Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &ext}}}}
	}
	x, y := app("first"), app("second")
	must(t, c.Create(ctx, x))
	state := func(x *api.NATMapping) string {
		var live api.NATMapping
		if c.Get(ctx, client.ObjectKeyFromObject(x), &live) != nil {
			return ""
		}
		if len(live.Finalizers) > 0 {
			t.Fatal("finalizer")
		}
		if len(live.Status.Decisions) > 0 {
			return live.Status.Decisions[0].Reason
		}
		return live.Status.Reason
	}
	eventually(t, "missing Service", func() bool { return state(x) == "WaitingService" })
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	must(t, c.Status().Update(ctx, svc))
	must(t, c.Create(ctx, g))
	refresh := func() bool { return c.Get(ctx, client.ObjectKey{Name: "edge"}, g) == nil }
	eventually(t, "identity", func() bool { return refresh() && g.Status.ConfirmationID != "" && state(x) == "Unconfirmed" })
	confirm := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}
	must(t, c.Create(ctx, confirm))
	ready := func() bool {
		p, ok := h.find(mapping.Add)
		return ok && p.Mapping.ExternalPort == 8443 && p.Mapping.TargetPort == 443 && p.Reservation == "Cooperative" && state(x) == "PendingProtection"
	}
	eventually(t, "first plan", ready)
	must(t, c.Create(ctx, y))
	eventually(t, "first conflict", func() bool { return state(x) == "Conflict" && state(y) == "Conflict" })
	must(t, c.Delete(ctx, y))
	eventually(t, "remaining", ready)
	time.Sleep(500 * time.Millisecond)
	before := len(d.Calls())
	time.Sleep(700 * time.Millisecond)
	if len(d.Calls()) != before {
		t.Fatal("write loop")
	}
	p, _ := h.find(mapping.Add)
	h.mu.Lock()
	h.old = []mapping.Prior{{Candidate: p.Candidate, Intent: mapping.Intent{Mapping: p.Mapping, BaseRevision: "8", MappingVersion: "9"}}}
	h.mu.Unlock()
	d.Partial(true)
	y = app("second")
	must(t, c.Create(ctx, y))
	eventually(t, "protect old", func() bool {
		_, keep := h.find(mapping.Keep)
		_, add := h.find(mapping.Add)
		return keep && !add && state(y) == "Conflict"
	})
	update := func() {
		if !refresh() {
			t.Fatal("gateway")
		}
		g.Spec.Policies[0].AllowedNamespaces = []api.Name{"other"}
		must(t, c.Update(ctx, g))
	}
	update()
	eventually(t, "independent cleanup", func() bool { _, ok := h.find(mapping.Cleanup); return ok && state(x) == "Denied" })
	must(t, c.Delete(ctx, y))
	h.mu.Lock()
	h.old = nil
	h.mu.Unlock()
	d.Partial(false)
	eventually(t, "restore policy", func() bool {
		if !refresh() {
			return false
		}
		g.Spec.Policies[0].AllowedNamespaces = []api.Name{"*"}
		return c.Update(ctx, g) == nil
	})
	eventually(t, "recompute", ready)
	var secrets core.SecretList
	must(t, c.List(ctx, &secrets, client.InNamespace("default")))
	var reservations api.VIPReservationList
	must(t, c.List(ctx, &reservations))
	if len(secrets.Items) != 1 || secrets.Items[0].Name != "api" || len(reservations.Items) > 0 || !refresh() || len(g.Finalizers) > 0 {
		t.Fatal("unexpected protection write")
	}
}
