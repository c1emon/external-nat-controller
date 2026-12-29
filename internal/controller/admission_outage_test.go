//go:build integration

package controller

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	registration "k8s.io/client-go/kubernetes/typed/admissionregistration/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

type dryRunObserver struct {
	http.RoundTripper
	missing *atomic.Int32
}

func (o *dryRunObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := o.RoundTripper.RoundTrip(req)
	if err == nil && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/natmappings") &&
		req.URL.Query().Get("dryRun") == "All" && resp.StatusCode < 300 {
		o.missing.Add(1)
	}
	return resp, err
}

// Start with no webhook, then interrupt only the API server route. The
// manager, its TLS listener, the gateway and the API server stay live.
func TestAdmissionOutage(t *testing.T) {
	ctx := t.Context()
	admin, c := localAPI(t)
	admin.QPS, admin.Burst = 500, 500
	seedSnapshot(t, c, false)
	var opts envtest.WebhookInstallOptions
	cfg, server := registeredFixture(t, admin, &opts)
	device := gatewaytest.New()
	conn, auth := gatewaytest.TLS(t, device)
	g := setupDevice(t, c, conn, auth)
	must(t, c.Create(ctx, g))
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}}))
	service := func(name, ip string) {
		t.Helper()
		s := &core.Service{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: "default"}, Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Ports: []core.ServicePort{{Port: 443}}}}
		must(t, c.Create(ctx, s))
		s.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: ip}}
		must(t, c.Status().Update(ctx, s))
	}
	app := func(name string, port int) *api.NATMapping {
		p := intstr.FromInt(port)
		return &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: "default"}, Spec: api.NATMappingSpec{
			Gateway: "edge", ServiceRef: api.ServiceReference{Name: api.Name(name)}, Mappings: []api.MappingGroup{{ExternalPorts: &p}},
		}}
	}
	service("web", "192.0.2.1")
	old, next := app("web", 8443), app("later", 8444)
	must(t, c.Create(ctx, old))
	must(t, c.Create(ctx, next))

	var missing atomic.Int32
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return &dryRunObserver{rt, &missing} })
	m, err := NewManager(cfg, "default", "0", server)
	must(t, err)
	must(t, Wire(m, Options{Namespace: "default", Controller: fixtureController, ManagedGateway: "edge"}))
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- Run(run, m) }()
	defer func() { cancel(); must(t, <-done) }()
	eventually(t, "native validation accepts dry-run before registration", func() bool { return missing.Load() >= 2 })
	if len(device.Calls()) != 0 || c.Get(ctx, client.ObjectKey{Name: "edge"}, g) != nil || hasNATFinalizer(g) {
		t.Fatal("gateway work before admission")
	}
	must(t, opts.Install(admin))
	eventually(t, "round trip enables gateway", func() bool {
		return c.Get(ctx, client.ObjectKey{Name: "edge"}, g) == nil && g.Status.ConfirmationID != ""
	})
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
	verified := func(a *api.NATMapping) bool {
		return c.Get(ctx, client.ObjectKeyFromObject(a), a) == nil && len(a.Status.Mappings) == 1 && len(a.Status.Mappings[0].Endpoints) == 1 && a.Status.Mappings[0].Endpoints[0].RuntimeVerified == "True"
	}
	eventually(t, "initial mapping", func() bool { return verified(old) })

	reg, err := registration.NewForConfig(admin)
	must(t, err)
	webhooks := reg.ValidatingWebhookConfigurations()
	live, err := webhooks.Get(ctx, opts.ValidatingWebhooks[0].Name, meta.GetOptions{})
	must(t, err)
	original := live.DeepCopy()
	for i := range live.Webhooks {
		u := *live.Webhooks[i].ClientConfig.URL + "/unavailable"
		live.Webhooks[i].ClientConfig.URL = &u
	}
	broken, err := webhooks.Update(ctx, live, meta.UpdateOptions{})
	must(t, err)
	eventually(t, "creation fails closed", func() bool {
		return apierrors.IsInternalError(c.Create(ctx, app("blocked", 8445), client.DryRunAll))
	})
	service("later", "192.0.2.2")
	must(t, c.Delete(ctx, old))
	eventually(t, "withdraw and remove finalizer without webhook", func() bool {
		return apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(old), old))
	})
	must(t, c.Get(ctx, client.ObjectKeyFromObject(next), next))
	if hasNATFinalizer(next) || next.Status.StartedUID != "" {
		t.Fatal("new mapping prepared during outage")
	}
	writes := 0
	for _, call := range device.Calls() {
		if call == "apply" {
			writes++
		}
	}
	if writes != 2 {
		t.Fatalf("expected one create and one delete, got %d writes", writes)
	}
	original.ResourceVersion = broken.ResourceVersion
	_, err = webhooks.Update(ctx, original, meta.UpdateOptions{})
	must(t, err)
	eventually(t, "fresh verification after recovery", func() bool { return verified(next) })
}

// Exercise the write barrier after the planner started a normal cycle. A
// transient loss must not leave a dispatch marker for an unsent request.
func TestAdmissionLostBeforeApply(t *testing.T) {
	e, g, a, db, p, d := fixture(t, "Independent")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	var down bool
	e.admissionGate = &admissionGate{
		tls: func(*http.Request) error { return nil },
		route: func(context.Context) error {
			if down {
				return errRouteFailed
			}
			return nil
		},
	}
	step := func() {
		t.Helper()
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			f.Decisions[p.Mapping.MappingID] = "Allow"
			v.inspect(f.Observation, true)
			if err := e.changedRecord(ctx, r); err != nil {
				return err
			}
			return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
		})
		must(t, err)
	}
	down = true
	step()
	restored, err := e.recover(ctx)
	must(t, err)
	saved := restored[string(a.UID)].Entries[p.Mapping.MappingID]
	if saved.Op != nil || saved.Base != "" || slices.Contains(d.Calls(), "apply") {
		t.Fatal("dispatched or retained a blocked create")
	}
	down = false
	step()
	step()
	if v.Version == "" || !d.Stop(p.Mapping.MappingID) {
		t.Fatal("missing initial create")
	}
	old := v.Version
	down = true
	step()
	if v.Version != old || v.Op.Kind != "Create" || v.Op.Pending {
		t.Fatal("blocked restore changed prior evidence")
	}
	down = false
	step()
	n := 0
	for _, call := range d.Calls() {
		if call == "apply" {
			n++
		}
	}
	if n != 2 || v.Op.Kind != "Restore" {
		t.Fatal("expected only a create and a subsequent authorized restore")
	}
}

func TestAdmissionLostDuringResume(t *testing.T) {
	e, g, d := emptyDevice(t)
	ctx := t.Context()
	g.Status.Paused = true
	id := fresh()
	g.Status.Incidents = []api.PauseIncident{{ID: id, Reason: "VerificationRequired"}}
	must(t, e.Client.Status().Update(ctx, g))
	x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "resume"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "Resume", IncidentID: api.ActionID(id)}}
	must(t, e.Client.Create(ctx, x))
	_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Actions: []api.NATGatewayAction{*x}, CleanupOnly: true}, Options{ManagedGateway: g.Name})
	must(t, err)
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(x), x))
	if x.Status.Phase != "" || g.Status.Incidents[0].ActionUID != "" {
		t.Fatal("management action started during outage")
	}
	before := len(d.Calls())
	e.admissionGate = &admissionGate{
		tls: func(*http.Request) error { return nil },
		route: func(context.Context) error {
			if len(d.Calls()) > before {
				return errRouteFailed
			}
			return nil
		},
	}
	_, err = e.process(ctx, Batch{Name: g.Name, Gateway: g, Actions: []api.NATGatewayAction{*x}}, Options{ManagedGateway: g.Name})
	if err != errSync || e.admissionGate.failures.Load() == 0 {
		t.Fatal("expected admission loss during read", err)
	}
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
	if !g.Status.Paused || len(g.Status.Incidents) != 1 || g.Status.ActionReceipt != "" {
		t.Fatal("cleared pause without admission")
	}
	e.admissionGate.route = func(context.Context) error { return nil }
	drive(t, e, g)
	if g.Status.Paused {
		t.Fatal("failed to recover after admission returned")
	}
}

func TestAdmissionLostBeforeClaim(t *testing.T) {
	e, _, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	e.admissionGate = &admissionGate{
		tls:   func(*http.Request) error { return nil },
		route: func(context.Context) error { return errRouteFailed },
	}
	current := func() bool { return true }
	if err := e.prepareReservation(ctx, db, a, p, current); err != errSync {
		t.Fatal("admission loss did not stop preparation", err)
	}
	reloaded, err := e.recover(ctx)
	must(t, err)
	v := reloaded[string(a.UID)].Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if v == nil || v.Creating || x != nil {
		t.Fatal("unexpected Claim or unresolved creation")
	}
	e.admissionGate.route = func(context.Context) error { return nil }
	must(t, e.prepareReservation(ctx, reloaded, a, p, current))
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x == nil || x.Spec.Intent != "Reserve" {
		t.Fatal("Claim did not recover")
	}
}
