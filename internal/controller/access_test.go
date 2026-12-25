//go:build integration

package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"strconv"
	"testing"
)

func setupDevice(t *testing.T, c client.Client, cfg gateway.Config, cred gateway.Credentials) *api.NATGateway {
	return namedDevice(t, c, cfg, cred, "edge", "api")
}
func namedDevice(t *testing.T, c client.Client, cfg gateway.Config, cred gateway.Credentials, name, secret string) *api.NATGateway {
	ctx := t.Context()
	p := api.GroupVersion.Group + "/"
	sec := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: secret, Namespace: "default", Annotations: map[string]string{p + "provider": cred.Provider, p + "host": cred.Host, p + "port": strconv.Itoa(int(cred.Port)), p + "ca-ref": cred.CARef}}, Type: core.SecretTypeBasicAuth, StringData: map[string]string{"username": cred.Username, "password": cred.Password}}
	must(t, c.Create(ctx, sec))
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: cfg.CARef, Namespace: "default"}, Data: map[string]string{"ca.crt": string(cfg.CAPEM)}}))
	port := int32(cfg.Port)
	all := []intstr.IntOrString{intstr.FromString("*")}
	return &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: api.NATGatewaySpec{Provider: cfg.Provider, Host: api.Name(cfg.Host), Port: &port, CARef: api.Name(cfg.CARef), Interface: "wan", CredentialsRef: api.Name(secret), ExternalIPGroups: []api.ExternalIPGroup{{Name: "public", Family: "IPv4", Addresses: []api.Name{"203.0.113.10"}}}, Policies: []api.Policy{{AllowedNamespaces: []api.Name{"*"}, AllowedVIPCIDRs: []api.Name{"*"}, AllowedExternalIPGroups: []string{"public"}, AllowedProtocols: []string{"TCP"}, AllowedModes: []string{"DNAT"}, AllowedExternalPorts: all, AllowedServicePorts: all}}}}
}
func TestAccess(t *testing.T) {
	cfg, c := localAPI(t)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}, Client: c}
	var opts envtest.WebhookInstallOptions
	w := install(t, &opts)
	w.Register("/validate", &admission.Webhook{Handler: check.Hook{Reader: c, Protect: e.protect, Policy: func(ctx context.Context) *mapping.Policy { return e.Read(ctx).Policy }}})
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
	if batch[0].Status.Result != "Succeeded" || batch[1].Status.Result != "Failed" || batch[2].Status.Reason != "UnsupportedFeature" || len(batch[3].Status.Entries) != 1 || completed(batch[4].Status) {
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
