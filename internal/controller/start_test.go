//go:build integration

package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"strings"
	"testing"
)

func TestStart(t *testing.T) {
	_, c := localAPI(t)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}, Client: c}
	d := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, d)
	g := setupDevice(t, c, cfg, auth)
	must(t, c.Create(ctx, g))
	must(t, e.mark(ctx, g, true))
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "demo", Namespace: "default", Finalizers: []string{"test.example/other"}}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{}}}}
	must(t, c.Create(ctx, a))
	db := inventory{}
	must(t, e.start(ctx, a, g, db, 1))
	r := db[string(a.UID)]
	if !started(a, r) || len(a.Finalizers) != 2 || len(d.Calls()) != 0 {
		t.Fatal("startup")
	}
	a.Annotations = map[string]string{"growth": strings.Repeat("x", 1<<20)}
	if fits(a, r, 1) {
		t.Fatal("no headroom")
	}
	must(t, c.Delete(ctx, r.secret))
	if _, err := e.recover(ctx); err == nil {
		t.Fatal("missing record")
	}
	must(t, c.Get(ctx, client.ObjectKeyFromObject(a), a))
	if e.start(ctx, a, g, inventory{}, 1) == nil {
		t.Fatal("restarted")
	}
}
