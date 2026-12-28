package admission

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	m "external-nat.clemon.icu/controller/internal/mapping"
	v1 "k8s.io/api/admission/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	a "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type expansionReader struct {
	client.Reader
	gateway api.NATGateway
	service core.Service
	reads   int
}

func (r *expansionReader) Get(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	switch x := obj.(type) {
	case *unstructured.Unstructured:
		raw, err := json.Marshal(r.gateway)
		if err != nil {
			return err
		}
		return x.UnmarshalJSON(raw)
	case *core.Service:
		r.reads++
		*x = r.service
		return nil
	}
	return fmt.Errorf("unexpected read %T", obj)
}

func expansionFixture() (*expansionReader, *api.NATMapping, *m.Policy) {
	all := []intstr.IntOrString{intstr.FromString("*")}
	gw := api.NATGateway{
		TypeMeta:   meta.TypeMeta{Kind: "NATGateway", APIVersion: api.GroupVersion.String()},
		ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "gateway"},
		Spec: api.NATGatewaySpec{
			Provider: "OPNsense", Host: "edge.example", Interface: "wan", CredentialsRef: "stub",
			ExternalIPGroups: []api.ExternalIPGroup{{Name: "public", Family: "IPv4", Addresses: []api.Name{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.4"}}},
			Policies:         []api.Policy{{AllowedNamespaces: []api.Name{"default"}, AllowedModes: []string{"DNAT"}, AllowedProtocols: []string{"*"}, AllowedVIPCIDRs: []api.Name{"*"}, AllowedExternalIPGroups: []string{"*"}, AllowedServicePorts: all, AllowedExternalPorts: all}},
		},
		Status: api.NATGatewayStatus{ExternalIPGroups: []api.GroupIdentity{{Name: "public", GroupID: "id"}}},
	}
	svc := core.Service{ObjectMeta: meta.ObjectMeta{UID: "svc"}, Spec: core.ServiceSpec{Type: "LoadBalancer"}}
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	for i := int32(1); i <= 60; i++ {
		svc.Spec.Ports = append(svc.Spec.Ports, core.ServicePort{Port: i, Protocol: "TCP"}, core.ServicePort{Port: i, Protocol: "UDP"})
	}
	ports := intstr.FromString("1-32")
	x := &api.NATMapping{
		TypeMeta:   meta.TypeMeta{Kind: "NATMapping", APIVersion: api.GroupVersion.String()},
		ObjectMeta: meta.ObjectMeta{Name: "app", Namespace: "default"},
		Spec:       api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ServicePorts: &ports}}},
	}
	return &expansionReader{gateway: gw, service: svc}, x, m.ParsePolicy("defaultFamilies: [IPv4]")
}

func TestAdmissionAuthorizedExpansion(t *testing.T) {
	reader, x, p := expansionFixture()
	var reserved int64
	h := Hook{Reader: reader, Policy: func(context.Context) *m.Policy { return p }, Capacity: func(_ context.Context, _ *api.NATMapping, n int64) bool { reserved = n; return true }}
	request := a.Request{}
	request.Kind.Kind, request.Operation = "NATMapping", v1.Create
	allow := func() bool {
		t.Helper()
		raw, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		request.Object.Raw = raw
		return h.allow(t.Context(), request)
	}
	if !allow() || reserved != 256 {
		t.Fatal("four static members times 32 pairs and both protocols should fit", reserved)
	}
	g := &x.Spec.Mappings[0]
	*g.ServicePorts = intstr.FromString("1-32,1")
	if allow() {
		t.Fatal("duplicate escaped the logical limit")
	}
	*g.ServicePorts = intstr.FromString("1-32,61")
	if allow() {
		t.Fatal("missing listener escaped the logical limit")
	}
	*g.ServicePorts = intstr.FromString("1-32")
	p.Limit = 64
	reader.gateway.Spec.Policies[0].AllowedNamespaces = nil
	if !allow() || reserved != 64 {
		t.Fatal("denied group influenced admission", reserved)
	}
	reader.gateway.Spec.ExternalIPGroups[0].Addresses = append(reader.gateway.Spec.ExternalIPGroups[0].Addresses, "203.0.113.5")
	if !allow() || reserved != 64 {
		t.Fatal("unauthorized count depends on hidden membership", reserved)
	}
	reader.gateway.Spec.Policies[0].AllowedNamespaces = []api.Name{"default"}
	x.Spec.ServiceRef.Namespace = "other"
	reader.reads = 0
	if !allow() || reader.reads != 0 || reserved != 32 {
		t.Fatal("unauthorized cross-namespace request used Service facts", reserved, reader.reads)
	}
	x.Spec.ServiceRef.Namespace = ""
	x.UID = "old"
	request.Operation = v1.Update
	request.OldObject.Raw, _ = json.Marshal(x)
	*g.ServicePorts = intstr.FromString("1-31")
	if !allow() {
		t.Fatal("a lowered limit blocked a shrinking update")
	}
	*g.ServicePorts = intstr.FromString("1-33")
	if allow() {
		t.Fatal("a lowered limit allowed growth")
	}
}

func TestAdmissionOverLimitReduction(t *testing.T) {
	reader, old, policy := expansionFixture()
	old.UID = "old"
	reader.gateway.Spec.ExternalIPGroups[0].Addresses = append(reader.gateway.Spec.ExternalIPGroups[0].Addresses, "203.0.113.5")
	var slots int64
	hook := Hook{Reader: reader, Policy: func(context.Context) *m.Policy { return policy },
		Capacity: func(_ context.Context, _ *api.NATMapping, n int64) bool {
			slots = n
			// Match the pre-start Secret budget, including cleanup.
			return n >= 0 && n <= m.MaxChoices && n*3584+32768 <= 1<<20
		}}
	allow := func(before, after *api.NATMapping) bool {
		t.Helper()
		request := a.Request{}
		request.Kind.Kind, request.Operation = "NATMapping", v1.Update
		request.OldObject.Raw, _ = json.Marshal(before)
		request.Object.Raw, _ = json.Marshal(after)
		slots = -1
		return hook.allow(t.Context(), request)
	}
	ports := func(expr string) *api.NATMapping {
		x := old.DeepCopy()
		*x.Spec.Mappings[0].ServicePorts = intstr.FromString(expr)
		return x
	}
	if Expanded(old, &reader.gateway, &reader.service, policy) != 320 {
		t.Fatal("expected 320 requests after gateway growth")
	}
	for _, expr := range []string{"1-31", "1-15,17-32"} {
		x := ports(expr)
		if Expanded(x, &reader.gateway, &reader.service, policy) != 310 || !allow(old, x) || slots != 0 {
			t.Fatalf("failed reduction to 310 for %s, reserved %d", expr, slots)
		}
	}
	for _, expr := range []string{"2-33", "1-30,33", "1-30,1", "1-33"} {
		if allow(old, ports(expr)) {
			t.Fatalf("accepted addition or duplicate in %s", expr)
		}
	}
	x := ports("1-15,17-32")
	x.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "updated"}
	if !allow(old, x) {
		t.Fatal("small metadata update prevented reduction")
	}
	x.Annotations["large"] = strings.Repeat("x", (1<<20)-(32<<10))
	if allow(old, x) || allow(ports("1-15,17-32"), x) {
		t.Fatal("metadata consumed the cleanup reserve")
	}
	if !allow(x, ports("1-15,17-32")) {
		t.Fatal("metadata release was blocked")
	}
	policy.Limit = 512
	if !allow(old, ports("1-15,17-32")) || slots != 0 || allow(old, ports("1-30,33")) {
		t.Fatal("byte-only overage failed to distinguish reduction from substitution")
	}
	if !allow(old, ports("1-25")) || slots != 250 {
		t.Fatal("ordinary expansion budget not restored below the limit", slots)
	}
	x = ports("1-24")
	x.Annotations = map[string]string{"large": strings.Repeat("x", 800<<10)}
	if allow(ports("1-25"), x) {
		t.Fatal("a reduction introduced a new byte overage")
	}
	hook.Capacity = func(context.Context, *api.NATMapping, int64) bool { return false }
	if allow(old, ports("1-31")) {
		t.Fatal("a shorter spec bypassed the bound Secret check")
	}
}

func TestAdmissionReductionSelectors(t *testing.T) {
	reader, old, policy := expansionFixture()
	old.UID = "old"
	current := old.DeepCopy()
	reduced := func() bool { return m.Reduction(old.Spec, current.Spec, policy, &reader.service) }
	g := &current.Spec.Mappings[0]
	g.Protocols = []api.Protocol{"UDP"}
	if !reduced() {
		t.Fatal("could not remove one inferred protocol")
	}
	g.Protocols = []api.Protocol{"UDP", "UDP"}
	*g.ServicePorts = intstr.FromString("1-10")
	if reduced() {
		t.Fatal("duplicate protocol consumed a different protocol's slot")
	}
	g.Protocols = nil
	ext := intstr.FromString("2-10,1")
	g.ExternalPorts = &ext
	if reduced() {
		t.Fatal("external and service ports were compared independently")
	}
	g.ExternalPorts = nil
	g.IPs = []api.Name{"192.0.2.9"}
	if reduced() {
		t.Fatal("changed target passed as a reduction")
	}
	g.IPs = nil
	group := api.GroupName("other")
	g.ExternalIPGroupRefs = &api.GroupRefs{IPv4: &group}
	if reduced() {
		t.Fatal("changed external group passed as a reduction")
	}
	g.ExternalIPGroupRefs = nil
	*old.Spec.Mappings[0].ServicePorts = intstr.FromString("1-65535")
	*g.ServicePorts = intstr.FromString("1-32767,32769-65535")
	if !reduced() {
		t.Fatal("large range reduction required candidate expansion")
	}
}

func TestAdmissionMixedProtocolReduction(t *testing.T) {
	reader, old, policy := expansionFixture()
	old.UID = "old"
	*old.Spec.Mappings[0].ServicePorts = intstr.FromString("1-4095")
	port := intstr.FromInt(5000)
	old.Spec.Mappings = append(old.Spec.Mappings, api.MappingGroup{ServicePorts: &port, Protocols: []api.Protocol{"TCP"}})
	if m.Count(old.Spec, policy) != m.MaxChoices {
		t.Fatal("expected a request at the pre-expansion budget")
	}
	hook := Hook{Reader: reader, Policy: func(context.Context) *m.Policy { return policy },
		Capacity: func(_ context.Context, _ *api.NATMapping, slots int64) bool { return slots == 0 }}
	request := a.Request{}
	request.Kind.Kind, request.Operation = "NATMapping", v1.Update
	request.OldObject.Raw, _ = json.Marshal(old)
	next := old.DeepCopy()
	*next.Spec.Mappings[0].ServicePorts = intstr.FromString("1-2047,2049-4095")
	request.Object.Raw, _ = json.Marshal(next)
	if !hook.allow(t.Context(), request) {
		t.Fatal("unrelated explicit protocol forced expansion of the unchanged implicit protocol selector")
	}
	next.Spec.Mappings[1].Protocols = []api.Protocol{"UDP"}
	request.Object.Raw, _ = json.Marshal(next)
	if hook.allow(t.Context(), request) {
		t.Fatal("port reduction also substituted a protocol")
	}
}

func TestLogicalCountSurvivesAlternativeBudget(t *testing.T) {
	reader, x, p := expansionFixture()
	x.UID = "old"
	g := &x.Spec.Mappings[0]
	g.Protocols = []api.Protocol{"TCP"}
	*g.ServicePorts = intstr.FromString("1-60")
	reader.gateway.Spec.ExternalIPGroups[0].Addresses = append(reader.gateway.Spec.ExternalIPGroups[0].Addresses, "203.0.113.5")
	for i := 2; i <= 100; i++ {
		reader.service.Status.LoadBalancer.Ingress = append(reader.service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: fmt.Sprintf("192.0.2.%d", i)})
	}
	r := m.Request{App: x, Gateway: &reader.gateway, Service: &reader.service, Policy: p}
	r.Resolve()
	if !r.OverLimit || r.CountLowerBound || len(r.Choices) != 0 || Size(r) != 300 || Expanded(x, r.Gateway, r.Service, p) != 300 {
		t.Fatal("temporary VIP budget truncated admission count", r.LogicalCount)
	}
	if count := m.Count(x.Spec, p); count != 60 {
		t.Fatal("unresolved count included protected members", count)
	}
}
