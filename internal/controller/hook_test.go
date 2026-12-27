//go:build integration

package controller

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestWebhook(t *testing.T) {
	cfg, c := localAPI(t)
	seedSnapshot(t, c, false)
	ctx := t.Context()
	src := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": "defaultFamilies: [IPv4]"}}
	must(t, c.Create(ctx, src))
	s := &Store{Reader: c, Writer: c, Namespace: "default"}
	guard := func(Snapshot) bool { return true }
	first := s.sync(ctx, guard)
	if !first.Current {
		t.Fatal("initial")
	}
	src.Data["policy.yaml"] = "defaultFamilies: [IPv6]"
	must(t, c.Update(ctx, src))
	if s.sync(ctx, func(Snapshot) bool { return false }).Current {
		t.Fatal("unaccounted revocation")
	}
	s.Writer = failedWrite{c, false}
	if x := s.sync(ctx, guard); x.Current || x.Committed != first.Source || x.Source == x.Committed {
		t.Fatal("uncommitted")
	}
	s.Writer = failedWrite{c, true}
	if !s.sync(ctx, guard).Current {
		t.Fatal("lost reply")
	}
	var damaged core.ConfigMap
	must(t, c.Get(ctx, client.ObjectKey{Name: SnapshotName, Namespace: "default"}, &damaged))
	damaged.Data["policy.yaml"] = "bad"
	must(t, c.Update(ctx, &damaged))
	s = &Store{Reader: c, Writer: c, Namespace: "default"}
	if s.Read(ctx).Policy != nil || s.sync(ctx, guard).Current {
		t.Fatal("damaged snapshot was silently replaced")
	}
	damaged.Data["policy.yaml"] = src.Data["policy.yaml"]
	must(t, c.Update(ctx, &damaged))
	must(t, c.Delete(ctx, src))
	s = &Store{Reader: c, Writer: c, Namespace: "default"}
	if x := s.sync(ctx, guard); x.Current || x.Policy.Families[0] != "IPv6" {
		t.Fatal("lost snapshot")
	}
	obj := func(group string) *unstructured.Unstructured {
		u := new(unstructured.Unstructured)
		must(t, u.UnmarshalJSON([]byte(`{"apiVersion":"external-nat.clemon.icu/v1alpha1","kind":"NATMapping","metadata":{"name":"app","namespace":"default"},"spec":{"gateway":"edge","serviceRef":{"name":"web","namespace":"other"},"mappings":[`+group+`]}}`)))
		return u
	}
	legacy := obj(`{"ips":null}`)
	must(t, c.Create(ctx, legacy))
	if ok, e := check.Historical(ctx, c, legacy, "NATMapping"); ok || e != nil {
		t.Fatal("legacy", e)
	}
	must(t, c.Delete(ctx, legacy))
	var opts envtest.WebhookInstallOptions
	w := install(t, &opts)
	d := gatewaytest.New()
	device, _ := gatewaytest.TLS(t, d)
	port := int32(device.Port)
	reader := &auditReader{Reader: c}
	gw := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "edge"}, Spec: api.NATGatewaySpec{Host: api.Name(device.Host), Provider: device.Provider, Port: &port, Interface: "wan", CredentialsRef: "api", CARef: api.Name(device.CARef)}}
	must(t, c.Create(ctx, gw))
	w.Register("/validate", &admission.Webhook{Handler: check.Hook{Reader: reader, Policy: func(ctx context.Context) *mapping.Policy { return s.Read(ctx).Policy }}})
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Start(run) }()
	must(t, opts.Install(cfg))
	bad := []string{`{"ips":null}`, `{"families":null}`, `{"protocols":null}`, `{"externalPorts":null}`, `{"servicePorts":null}`, `{"other":true}`, `{"servicePorts":"90-3"}`}
	for range 100 {
		if c.Create(ctx, obj(bad[0]), client.DryRunAll) != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, g := range bad {
		if c.Create(ctx, obj(g), client.DryRunAll, client.FieldValidation("Ignore")) == nil {
			t.Fatal(g)
		}
	}
	a := obj(`{"ips":["192.0.2.10"],"servicePorts":443}`)
	missing := a.DeepCopy()
	must(t, unstructured.SetNestedField(missing.Object, "missing", "spec", "gateway"))
	must(t, c.Create(ctx, missing, client.DryRunAll))
	must(t, c.Create(ctx, a, client.DryRunAll))
	must(t, c.Create(ctx, a))
	engine := &Engine{Store: &Store{Reader: reader, Namespace: "default"}}
	for _, name := range []api.Name{"web", "absent"} {
		denied := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: "default"}, Spec: api.NATMappingSpec{ServiceRef: api.ServiceReference{Name: name, Namespace: "other"}}}
		if engine.resolve(ctx, denied, gw, s.Read(ctx).Policy).Reason != "ReferenceDenied" {
			t.Fatal("disclosure")
		}
	}
	u := obj(bad[1])
	u.SetResourceVersion(a.GetResourceVersion())
	if c.Update(ctx, u) == nil {
		t.Fatal("update")
	}
	if c.Patch(ctx, a, client.RawPatch(types.JSONPatchType, []byte(`[{"op":"replace","path":"/spec/mappings/0","value":{"ips":null}}]`))) == nil {
		t.Fatal("patch")
	}
	must(t, c.Patch(ctx, a, client.RawPatch(types.JSONPatchType, []byte(`[{"op":"remove","path":"/spec/mappings/0/ips"}]`))))
	cancel()
	must(t, <-done)
	if c.Update(ctx, a) == nil {
		t.Fatal("fail open")
	}
	a.SetFinalizers([]string{finalizer})
	must(t, c.Update(ctx, a))
	badFinal := a.DeepCopy()
	badFinal.SetFinalizers(nil)
	must(t, unstructured.SetNestedField(badFinal.Object, "other", "spec", "gateway"))
	if c.Update(ctx, badFinal) == nil {
		t.Fatal("spec bypass")
	}
	a.SetFinalizers(nil)
	must(t, c.Update(ctx, a))
	a.Object["status"] = map[string]any{"observedGeneration": int64(1)}
	must(t, c.Status().Update(ctx, a))
	if reader.services.Load() != 0 || len(d.Calls()) != 0 {
		t.Fatal("device call")
	}
}

type auditReader struct {
	client.Reader
	services atomic.Int32
}

func (r *auditReader) Get(ctx context.Context, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if _, ok := o.(*core.Service); ok {
		r.services.Add(1)
	}
	return r.Reader.Get(ctx, k, o, opts...)
}
