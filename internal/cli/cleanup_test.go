package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/controller"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestCleanupSelection(t *testing.T) {
	for _, pair := range []string{"", "a", "a=", "=b", "*=b", "a=*", " a=b", "a=b=c", "a=" + strings.Repeat("中", 43)} {
		if _, err := cleanupSelection(options{yes: true, incidents: []string{pair}}); err == nil {
			t.Errorf("accepted %q", pair)
		}
	}
	for _, o := range []options{{}, {yes: true}, {entry: "a", yes: true, incidents: []string{"a=b"}}, {entry: "a", incidents: []string{"a=b"}}, {yes: true, incidents: []string{"a=b", "a=c"}}} {
		if _, err := cleanupSelection(o); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
}

func cleanupFixture(t *testing.T) (*api.NATMapping, *api.NATGateway, options, func() *fake.ClientBuilder) {
	t.Helper()
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "apps", UID: "app"}, Spec: api.NATMappingSpec{Gateway: "edge"}}
	g := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "gw"}}
	g.Status.GatewayUID = string(g.UID)
	a.Status.StartedUID = "app"
	a.Status.StartBinding = fmt.Sprintf("%x", sha256.Sum256([]byte("app\x00record")))
	for _, id := range []api.ActionID{"a", "b", "c"} {
		a.Status.CleanupReviews = append(a.Status.CleanupReviews, api.CleanupReview{CleanupEntry: api.CleanupEntry{EntryID: id, IncidentID: "incident-" + id}, Protocol: "TCP", Address: "192.0.2.1", Port: 80, Target: "10.0.0.1", TargetPort: 8080})
	}
	s := runtime.NewScheme()
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := core.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return a, g, options{namespace: "apps", name: "web", controllerNamespace: "control", entry: "a"}, func() *fake.ClientBuilder { return fake.NewClientBuilder().WithScheme(s).WithObjects(a, g) }
}

func TestCleanupPublic(t *testing.T) {
	cleanupAction := Runner{}.cleanupAction
	a, g, o, b := cleanupFixture(t)
	c := b().WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*core.Secret); ok {
			t.Fatal("unexpected secret read")
		}
		return c.Get(ctx, k, obj, opts...)
	}})
	c1 := c.Build()
	x, p, err := cleanupAction(t.Context(), c1, o)
	if err != nil || x.Gateway != "edge" || x.Action != "ConfirmMappingCleanup" || *x.MappingRef != (api.ObjectReference{Namespace: "apps", Name: "web", UID: "app"}) || !slices.Equal(x.Entries, []api.CleanupEntry{a.Status.CleanupReviews[0].CleanupEntry}) {
		t.Fatal(x, err)
	}
	for _, field := range []string{"apps/web", "app", "edge", "gw", "incident-a", "192.0.2.1", "8080", "10.0.0.1", "TCP", "迟到写入"} {
		if !strings.Contains(p, field) {
			t.Errorf("missing %s", field)
		}
	}
	o.yes, o.entry, o.incidents = true, "", []string{"b=incident-b", "a=incident-a"}
	x, _, err = cleanupAction(t.Context(), c1, o)
	if err != nil || !slices.Equal(x.Entries, []api.CleanupEntry{a.Status.CleanupReviews[1].CleanupEntry, a.Status.CleanupReviews[0].CleanupEntry}) {
		t.Fatal(x, err)
	}
	o.incidents[1] = "a=expired"
	if _, _, err = cleanupAction(t.Context(), c1, o); err == nil {
		t.Fatal("accepted stale batch")
	}
	o.incidents = o.incidents[:1]
	g.Status.PendingRound = "pending"
	if _, _, err = cleanupAction(t.Context(), b().Build(), o); err == nil {
		t.Fatal("pending round")
	}
	g.Status.PendingRound = ""
	g.Status.GatewayUID = "old"
	if _, _, err = cleanupAction(t.Context(), b().Build(), o); err == nil {
		t.Fatal("gateway identity changed")
	}
}

func TestCleanupRestricted(t *testing.T) {
	cleanupAction := Runner{ReadCleanupReviews: controller.ReadCleanupReviews}.cleanupAction
	a, _, o, b := cleanupFixture(t)
	owner := mapping.Owner{GatewayUID: "gw", MappingUID: "app", ServiceUID: "svc", GroupID: "group"}
	m, err := mapping.Identify(owner, gateway.Mapping{Mode: "DNAT", AddressType: "Dynamic", Interface: "wan", Family: "IPv4", Protocol: "TCP", TargetAddress: "10.0.0.1", TargetPort: 8080, ExternalPort: 80, Metadata: &gateway.Metadata{Description: "private-marker"}})
	if err != nil {
		t.Fatal(err)
	}
	o.entry = fmt.Sprintf("%x", sha256.Sum256([]byte(m.MappingID+"/2/")))
	data, err := json.Marshal(map[string]any{
		"Format": 3, "App": client.ObjectKeyFromObject(a), "AppUID": "app", "Gateway": "edge", "GatewayUID": "gw", "Connection": "private-marker", "UID": "record",
		"Entries": map[string]any{m.MappingID: map[string]any{
			"Mapping": m, "Owner": owner, "Group": "public", "Generation": 1, "Policy": "policy", "Reservation": "Independent", "Service": client.ObjectKey{Namespace: "apps", Name: "svc"},
			"Base": "1", "Version": "2", "Cleaning": true,
			"Op":     map[string]string{"ID": "op", "Term": "closed", "Round": "old", "Kind": "Create", "Expected": "1"},
			"Review": map[string]string{"EntryID": o.entry, "IncidentID": "current"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(data)
	const purpose = "external-nat.clemon.icu/mapping"
	s := &core.Secret{ObjectMeta: meta.ObjectMeta{Namespace: "control", Name: "external-nat-mapping-app", UID: "record", Labels: map[string]string{purpose: "app"}}, Type: purpose, Data: map[string][]byte{"journal": data, "checksum": checksum[:]}}
	if _, _, err := cleanupAction(t.Context(), b().Build(), o); err == nil {
		t.Fatal("missing record")
	}
	withRecord := func() client.Client { return b().WithObjects(s).Build() }
	if _, _, err := (Runner{}).cleanupAction(t.Context(), withRecord(), o); err == nil {
		t.Fatal("restricted review without a reader")
	}
	x, p, err := cleanupAction(t.Context(), withRecord(), o)
	if err != nil || x.Entries[0].IncidentID != "current" || !strings.Contains(p, "wan") || !strings.Contains(p, "原生规则") || strings.Contains(p, "private-marker") {
		t.Fatal(err, "restricted projection failed")
	}
	r := a.Status.CleanupReviews[0]
	r.CleanupEntry = x.Entries[0]
	r.Address = ""
	a.Status.CleanupReviews = []api.CleanupReview{r}
	if _, _, err := cleanupAction(t.Context(), withRecord(), o); err != nil {
		t.Fatal(err)
	}
	a.Status.CleanupReviews[0].IncidentID = "old"
	if _, _, err := cleanupAction(t.Context(), withRecord(), o); err == nil {
		t.Fatal("mismatched incident")
	}
	a.Status.CleanupReviews = nil
	a.Status.StartBinding = "wrong"
	if _, _, err := cleanupAction(t.Context(), withRecord(), o); err == nil {
		t.Fatal("replaced journal")
	}
}
