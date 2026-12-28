//go:build integration

package controller

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	core "k8s.io/api/core/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestTwoGatewayHandoff(t *testing.T) {
	e, g, d := emptyDeviceWithClaims(t, true)
	ctx := t.Context()
	c := fixtureAdmin(e)
	must(t, c.Create(ctx, &core.Namespace{ObjectMeta: meta.ObjectMeta{Name: "second-team"}}))
	other := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, other)
	cfg.CARef = "other-ca"
	auth.CARef = cfg.CARef
	h := namedDevice(t, c, cfg, auth, "other", "second")
	must(t, c.Create(ctx, h))
	identity(h)
	h.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, h))
	policy := new(core.ConfigMap)
	must(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: PolicyName}, policy))
	mode := func(name string) {
		policy.Data = map[string]string{"policy.yaml": fixturePolicy(name) + "\ncrossNamespaceRefs:\n  - from: [second-team]\n    to: [default]"}
		must(t, c.Update(ctx, policy))
	}
	mode("Cooperative")
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Namespace: "default", Name: "web"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
	class := fixtureLBClass
	svc.Spec.LoadBalancerClass = &class
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	must(t, c.Status().Update(ctx, svc))
	app := func(gw *api.NATGateway) *api.NATMapping {
		port := intstr.FromInt(8443)
		a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: "default", Name: gw.Name}, Spec: api.NATMappingSpec{Gateway: api.Name(gw.Name), ServiceRef: api.ServiceReference{Name: api.Name(svc.Name)}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
		if gw == h {
			a.Namespace = "second-team"
			a.Spec.ServiceRef.Namespace = api.Name(svc.Namespace)
		}
		must(t, c.Create(ctx, a))
		return a
	}
	a, b := app(g), app(h)
	step := func(gw *api.NATGateway, m *api.NATMapping) {
		t.Helper()
		must(t, c.Get(ctx, client.ObjectKeyFromObject(gw), gw))
		batch := Batch{Name: gw.Name, Gateway: gw}
		var acts api.NATGatewayActionList
		must(t, c.List(ctx, &acts))
		for _, x := range acts.Items {
			if string(x.Spec.Gateway) == gw.Name {
				batch.Actions = append(batch.Actions, x)
			}
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(m), m); err == nil {
			batch.Mappings = []api.NATMapping{*m}
		} else if !errors.IsNotFound(err) {
			t.Fatal(err)
		}
		_, err := e.process(ctx, batch, Options{writeGateways: []string{"edge", "other"}})
		must(t, err)
	}
	get := func() *VIPReservationClaim {
		t.Helper()
		var l VIPReservationClaimList
		must(t, c.List(ctx, &l))
		if len(l.Items) == 0 {
			return nil
		}
		if len(l.Items) != 1 {
			t.Fatal("duplicate reservations")
		}
		return &l.Items[0]
	}
	signal := func(x *VIPReservationClaim, result string) {
		x.Status = VIPReservationClaimStatus{ObservedGeneration: x.Generation, RequestID: x.Spec.RequestID, Result: result}
		must(t, c.Status().Update(ctx, x))
	}
	writes := func(d *gatewaytest.Device) int {
		n := 0
		for _, v := range d.Calls() {
			if v == "apply" {
				n++
			}
		}
		return n
	}
	step(g, a)
	step(h, b)
	x := get()
	if x == nil || x.Spec.ServiceRef == nil || x.Spec.ServiceRef.Namespace != svc.Namespace || x.Spec.ServiceRef.UID != string(svc.UID) || writes(d)+writes(other) != 0 {
		t.Fatal("early write")
	}
	signal(x, "Reserved")
	for range 3 {
		step(g, a)
		step(h, b)
	}
	if writes(d) != 1 || writes(other) != 1 || get().UID != x.UID {
		t.Fatal("not shared", writes(d), writes(other))
	}
	// Freeze affects new business, not a verified prior declaration.
	toggle := func(action string) {
		x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{GenerateName: "toggle-"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: action, ConfirmationID: api.ActionID(g.Status.FreezeControls[0].ConfirmationID)}}
		must(t, c.Create(ctx, x))
		step(g, a)
		must(t, c.Get(ctx, client.ObjectKeyFromObject(x), x))
		if x.Status.Result != "Succeeded" {
			t.Fatal(action, x.Status.Reason)
		}
	}
	toggle("Freeze")
	if len(a.Status.Mappings) != 1 {
		t.Fatal("missing active mapping")
	}
	prior := a.Status.Mappings[0]
	if !d.Stop(prior.MappingID) {
		t.Fatal("missing declaration")
	}
	d.DropNextApply()
	for range 3 {
		step(g, a)
	}
	must(t, c.Get(ctx, client.ObjectKeyFromObject(a), a))
	if writes(d) != 2 || len(a.Status.Mappings) != 1 || a.Status.Mappings[0].MappingVersion == prior.MappingVersion || a.Status.Eligible != "True" {
		t.Fatal("frozen restore", a.Status.Decisions, writes(d))
	}
	toggle("Unfreeze")
	mode("Independent")
	step(g, a)
	step(h, b)
	must(t, c.Get(ctx, client.ObjectKeyFromObject(a), a))
	if len(a.Status.Decisions) == 0 || a.Status.Decisions[0].Reason != "ReservationModeChangePending" || get().Spec.Intent != "Reserve" {
		t.Fatal("mode transition", a.Status.Decisions)
	}
	must(t, c.Delete(ctx, a))
	for range 4 {
		step(g, a)
	}
	remaining, err := e.recover(ctx)
	must(t, err)
	if remaining[string(b.UID)] == nil || len(remaining[string(b.UID)].Entries) != 1 {
		t.Fatal("missing receiving journal")
	}
	for _, ref := range remaining[string(b.UID)].Entries {
		if ref.Handoff == "" {
			t.Fatal("missing cross-secret fence")
		}
	}
	if get().Spec.Intent != "Reserve" || writes(d) != 3 || writes(other) != 1 {
		t.Fatal("premature release")
	}
	must(t, c.Delete(ctx, b))
	for range 4 {
		step(h, b)
	}
	x = get()
	if x == nil || x.Spec.Intent != "Release" || writes(other) != 2 {
		t.Fatal("missing last release")
	}
	signal(x, "Released")
	_, sweepErr := e.process(ctx, Batch{}, Options{})
	must(t, sweepErr)
	for range 3 {
		step(h, b)
	}
	if get() != nil {
		t.Fatal("stuck release")
	}
	// Recreate both users and invalidate their shared request. The first
	// gateway must durably withdraw both references before any renewal.
	mode("Cooperative")
	a, b = app(g), app(h)
	step(g, a)
	step(h, b)
	x = get()
	if x == nil {
		t.Fatal("new reserve")
	}
	signal(x, "Reserved")
	for range 2 {
		step(g, a)
		step(h, b)
	}
	// Both requests advance generation but retain the same selected entry.
	// The receivers must recheck that demand without waiting for each other.
	for _, m := range []*api.NATMapping{a, b} {
		must(t, c.Get(ctx, client.ObjectKeyFromObject(m), m))
		port := intstr.FromInt(443)
		m.Spec.Mappings[0].ServicePorts = &port
		must(t, c.Update(ctx, m))
	}
	signal(get(), "Invalidated")
	step(g, a)
	records, err := e.recover(ctx)
	must(t, err)
	count := 0
	for _, r := range records {
		for _, v := range r.Entries {
			if !v.Cleaning || !v.Invalidated {
				t.Fatal("partial invalidation")
			}
			count++
		}
	}
	if count != 2 || get().Spec.RequestID != x.Spec.RequestID {
		t.Fatal("renewed before all withdrawals")
	}
	for range 3 {
		step(g, a)
		step(h, b)
	}
	if got := get(); got == nil || got.Spec.Intent != "Reserve" || got.Spec.RequestID == x.Spec.RequestID {
		t.Fatal("renewal")
	}

	// Withdraw the surviving gateway first. The other gateway cannot see
	// its checks and might still be offline when the survivor reconciles again.
	x = get()
	signal(x, "Reserved")
	for range 3 {
		step(g, a)
		step(h, b)
	}
	signal(get(), "Invalidated")
	must(t, c.Delete(ctx, b))
	for range 4 {
		step(g, a)
	}
	records, err = e.recover(ctx)
	must(t, err)
	ra := records[string(a.UID)]
	if ra == nil || len(ra.Entries) != 1 || get().Spec.RequestID != x.Spec.RequestID {
		t.Fatal("lost the survivor while the other gateway was offline")
	}
	for _, v := range ra.Entries {
		if !v.WaitingRenewal || !v.Withdrawn || v.RenewID != "" {
			t.Fatal("need a durable receiver, without staging renewal before peer withdrawal")
		}
	}
	for range 4 {
		step(h, b)
	}
	if got := get(); got == nil || releasing(got) || got.Spec.RequestID != x.Spec.RequestID {
		t.Fatal("withdrawing gateway decided for the waiting receiver")
	}
	step(g, a)
	if got := get(); got == nil || got.UID != x.UID || got.Spec.Intent != "Reserve" || got.Spec.RequestID == x.Spec.RequestID {
		t.Fatal("waiting receiver failed to renew after peer withdrawal")
	}

	// This time both applications want the endpoint when g is elected,
	// then g's application is deleted before its next reconciliation.
	b = app(h)
	x = get()
	signal(x, "Reserved")
	for range 3 {
		step(g, a)
		step(h, b)
	}
	signal(get(), "Invalidated")
	for range 3 {
		step(g, a)
	}
	records, err = e.recover(ctx)
	must(t, err)
	ra = records[string(a.UID)]
	if ra == nil || len(ra.Entries) != 1 {
		t.Fatal("missing initial receiver")
	}
	for _, v := range ra.Entries {
		if !v.WaitingRenewal {
			t.Fatal("first gateway did not record its demand")
		}
	}
	must(t, c.Delete(ctx, a))
	for range 3 {
		step(h, b)
	}
	records, err = e.recover(ctx)
	must(t, err)
	if rb := records[string(b.UID)]; rb == nil || len(rb.Entries) != 1 {
		t.Fatal("survivor delegated renewal to a deleted receiver")
	}
	for range 4 {
		step(g, a)
	}
	step(h, b)
	if got := get(); got == nil || got.UID != x.UID || releasing(got) || got.Spec.Intent != "Reserve" || got.Spec.RequestID == x.Spec.RequestID {
		t.Fatal("survivor failed to renew the original Claim after receiver deletion")
	}
}
