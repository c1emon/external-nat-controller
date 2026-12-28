//go:build integration

package controller

import (
	"context"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestExplicitFrozenDNATSwitch(t *testing.T) {
	_, c := localAPI(t)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Namespace: "default"}}
	g := dualSlots().Gateway
	g.Name = "edge"
	g.Spec.IPv6.Rules[0] = api.IPv6Rule{CIDRs: []api.Name{"2600::/48"}, Mode: "Firewall"}
	g.Spec.ExternalIPGroups[1].Default = true
	group := api.GroupName("other")
	g.Spec.ExternalIPGroups = append(g.Spec.ExternalIPGroups, api.ExternalIPGroup{Name: group, Family: "IPv6", Addresses: []api.Name{"2600:1::1"}})
	g.Status.Frozen = []string{string(group)}
	next := g.Spec.DeepCopy()
	next.IPv6.Rules[0] = api.IPv6Rule{CIDRs: []api.Name{"2600::/64"}, Mode: "DNAT"}
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "app", Namespace: "default"}, Spec: api.NATMappingSpec{
		Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{
			IPs: []api.Name{"2600:0:0:1::1"}, ExternalIPGroupRefs: &api.GroupRefs{IPv6: &group},
		}},
	}}
	must(t, c.Create(ctx, app))
	if frozenChange(*g, *next) || e.frozenReferences(ctx, *g, *next) {
		t.Fatal("unrelated frozen group blocked a switch")
	}
	app.Spec.Mappings[0].IPs[0] = "2600::40"
	must(t, c.Update(ctx, app))
	if !e.frozenReferences(ctx, *g, *next) {
		t.Fatal("explicit DNAT target bypassed freeze")
	}
}

func TestAccess(t *testing.T) {
	cfg, c := localAPI(t)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}, Client: c}
	var opts envtest.WebhookInstallOptions
	w := install(t, &opts)
	w.Register("/validate", &admission.Webhook{Handler: check.Hook{Reader: c, Protect: e.protectAdmission, Policy: func(ctx context.Context) *mapping.Policy { return e.Read(ctx).Policy }}})
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.Start(run) }()
	defer func() { cancel(); must(t, <-done) }()
	must(t, opts.Install(cfg))
	d := gatewaytest.New()
	conf, auth := gatewaytest.TLS(t, d)
	g := setupDevice(t, c, conf, auth)
	must(t, c.Create(ctx, g))
	save := func() { old := g.Status; identity(g); must(t, e.save(ctx, g, old)) }
	save()
	dup := g.DeepCopy()
	dup.ObjectMeta = meta.ObjectMeta{Name: "another"}
	if c.Create(ctx, dup) == nil {
		t.Fatal("duplicate")
	}
	bad := g.Spec
	bad.Host = "other.invalid"
	if _, err := e.connect(ctx, bad, &authVersions{}); err == nil || len(d.Calls()) > 0 {
		t.Fatal("binding")
	}
	var refs authVersions
	cl, err := e.connect(ctx, g.Spec, &refs)
	must(t, err)
	cl.Close()
	if !refs.current(ctx, e, g) {
		t.Fatal("initial auth versions")
	}
	var trust core.ConfigMap
	must(t, c.Get(ctx, client.ObjectKey{Name: string(g.Spec.CARef), Namespace: "default"}, &trust))
	trust.Labels = map[string]string{"rotation": "test"}
	must(t, c.Update(ctx, &trust))
	if refs.current(ctx, e, g) {
		t.Fatal("stale trust")
	}
	id := g.Status.ConfirmationID
	act := func(action string) *api.NATGatewayAction {
		x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{GenerateName: "action-"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: action, ConfirmationID: api.ActionID(id)}}
		if action == "ConfirmMappingCleanup" {
			x.Spec.ConfirmationID = ""
			x.Spec.MappingRef = &api.ObjectReference{Namespace: "default", Name: "x", UID: "1"}
			x.Spec.Entries = []api.CleanupEntry{{EntryID: "e", IncidentID: "i"}}
		}
		must(t, c.Create(ctx, x))
		return x
	}
	prevStatus := g.Status
	g.Status.Retired = true
	must(t, e.save(ctx, g, prevStatus))
	retired := []api.NATGatewayAction{*act("ConfirmCapabilities")}
	must(t, e.actions(ctx, g, retired, true))
	if retired[0].Status.Result != "Failed" || g.Status.ConfirmedBy != "" {
		t.Fatal("retired confirmation")
	}
	must(t, c.Delete(ctx, &retired[0]))
	move := g.DeepCopy()
	move.Spec.Host = "other.invalid"
	if c.Update(ctx, move) == nil {
		t.Fatal("retired move")
	}
	prevStatus = g.Status
	g.Status.Retired = false
	must(t, e.save(ctx, g, prevStatus))
	x, y := act("ConfirmCapabilities"), act("ConfirmCapabilities")
	if c.Delete(ctx, x) == nil {
		t.Fatal("early delete")
	}
	prev := g.Status
	g.Status.PendingAction = string(x.UID)
	g.Status.ConfirmedBy = string(x.UID)
	g.Status.ConfirmationID = fresh()
	must(t, e.save(ctx, g, prev))
	batch := []api.NATGatewayAction{*x, *y, *act("Freeze"), *act("ConfirmMappingCleanup"), *act("Freeze")}
	batch[4].Status.Phase = "Running"
	must(t, c.Status().Update(ctx, &batch[4]))
	must(t, e.actions(ctx, g, batch, true))
	if batch[0].Status.Result != "Succeeded" || batch[1].Status.Result != "Failed" || batch[2].Status.Reason != "StaleConfirmation" || len(batch[3].Status.Entries) != 1 || completed(batch[4].Status) {
		t.Fatal("transition")
	}
	prev = g.Status
	g.Status.PendingAction = string(x.UID)
	must(t, e.save(ctx, g, prev))
	for i := range 4 {
		must(t, c.Delete(ctx, &batch[i]))
	}
	must(t, e.actions(ctx, g, nil, true))
	if g.Status.PendingAction != "" {
		t.Fatal("deleted completed action")
	}
	batch[4].Status = batch[2].Status
	must(t, c.Status().Update(ctx, &batch[4]))
	must(t, c.Delete(ctx, &batch[4]))
	prior := g.Status.ExternalIPGroups[0].GroupID
	g.Spec.ExternalIPGroups[0].Addresses[0] = "203.0.113.2"
	g.Spec.Timeouts = &api.Timeouts{Read: "2s"}
	must(t, c.Update(ctx, g))
	save()
	if g.Status.ConfirmedBy == "" || g.Status.ExternalIPGroups[0].GroupID != prior {
		t.Fatal("identity")
	}
	host := g.Spec.Host
	g.Spec.Host = "other.invalid"
	must(t, c.Update(ctx, g))
	back := g.DeepCopy()
	back.Spec.Host = host
	if c.Update(ctx, back) == nil {
		t.Fatal("unrecorded change")
	}
	save()
	g.Spec.Host = host
	must(t, c.Update(ctx, g))
	save()
	if g.Status.ConfirmedBy != "" || g.Status.ConfirmationID == id {
		t.Fatal("replayed")
	}
	xmap := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "app", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{Families: []api.Family{"IPv4"}}}}}
	must(t, c.Create(ctx, xmap))
	g.Spec.Policies = nil
	g.Spec.ExternalIPGroups = nil
	if c.Update(ctx, g) == nil || c.Delete(ctx, g) == nil {
		t.Fatal("bypassed protection")
	}
	must(t, c.Delete(ctx, xmap))
	must(t, c.Delete(ctx, g))
	g.ObjectMeta = meta.ObjectMeta{Name: "edge"}
	must(t, c.Create(ctx, g))
	save()
	if g.Status.ConfirmationID == id || g.Status.ConfirmedBy != "" {
		t.Fatal("rebuilt")
	}
}
