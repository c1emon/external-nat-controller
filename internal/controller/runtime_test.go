//go:build integration

package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"testing"
	"time"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func localAPI(t *testing.T) (*rest.Config, client.Client) {
	local := false
	env := &envtest.Environment{UseExistingCluster: &local, CRDDirectoryPaths: []string{"../../charts/external-nat-controller/crds"}, ErrorIfCRDPathMissing: true}
	cfg, e := env.Start()
	if e != nil && env.Config != nil {
		_ = env.Stop()
	}
	must(t, e)
	t.Cleanup(func() { must(t, env.Stop()) })
	m, e := NewManager(cfg, "default", "0", nil)
	must(t, e)
	c, e := client.New(cfg, client.Options{Scheme: m.GetScheme()})
	must(t, e)
	return cfg, c
}
func TestRouting(t *testing.T) {
	cfg, c := localAPI(t)
	ctx := t.Context()
	must(t, c.Create(ctx, &core.Namespace{ObjectMeta: meta.ObjectMeta{Name: "other"}}))
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
	must(t, c.Create(ctx, svc))
	other := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "other"}, Spec: *svc.Spec.DeepCopy()}
	other.Spec.ClusterIP = ""
	other.Spec.ClusterIPs = nil
	other.Spec.Ports[0].NodePort = 0
	must(t, c.Create(ctx, other))
	var a *api.NATMapping
	for i, n := range []string{"one", "two", "one"} {
		ns := "default"
		if i == 1 {
			ns = "other"
		}
		a = &api.NATMapping{ObjectMeta: meta.ObjectMeta{GenerateName: "app-", Namespace: ns}, Spec: api.NATMappingSpec{Gateway: api.Name(n), ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{}}}}
		must(t, c.Create(ctx, a))
	}
	for i := range 2 {
		m, e := NewManager(cfg, "default", "0", nil)
		must(t, e)
		events := make(chan Batch, 100)
		must(t, Setup(m, "default", healthz.Ping, func(ctx context.Context, b Batch) (time.Duration, error) {
			select {
			case events <- b:
			case <-ctx.Done():
			}
			return 0, nil
		}))
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- m.Start(run) }()
		next := func() Batch {
			select {
			case b := <-events:
				return b
			case <-time.After(10 * time.Second):
				t.Fatal("missing event")
			case e := <-done:
				t.Fatalf("stopped %v", e)
			}
			return Batch{}
		}
		quiet := func() {
			select {
			case b := <-events:
				t.Fatalf("unexpected %s", b.Name)
			case <-time.After(300 * time.Millisecond):
			}
		}
		seen := map[string]int{}
		for len(seen) < 2 {
			b := next()
			seen[b.Name] = len(b.Mappings)
		}
		if seen["one"] != 2-i || seen["two"] != 1 {
			t.Fatal(seen)
		}
		quiet()
		if i == 0 {
			svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
			must(t, c.Status().Update(ctx, svc))
			if next().Name != "one" {
				t.Fatal("wrong namespace")
			}
			quiet()
			a.Status.ObservedGeneration = 1
			must(t, c.Status().Update(ctx, a))
			quiet()
			must(t, c.Delete(ctx, a))
			if b := next(); b.Name != "one" || len(b.Mappings) != 1 {
				t.Fatal("stale set")
			}
		}
		cancel()
		must(t, <-done)
	}
}
