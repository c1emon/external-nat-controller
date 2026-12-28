package mapping

import (
	"fmt"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestInferredProtocolsFillChoiceBudgetBeforePortError(t *testing.T) {
	r := mixedRequest()
	r.Policy.Limit = MaxChoices
	g := &r.App.Spec.Mappings[0]
	for i := 1; i <= MaxChoices/2; i++ {
		g.IPs = append(g.IPs, api.Name(fmt.Sprintf("fd92::%x", i)))
	}
	r.Resolve()
	if len(r.Choices) != MaxChoices || r.OverLimit {
		t.Fatal("expected exactly one full choice budget")
	}
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{})
	r.Resolve()
	if len(r.Choices) != 0 || !r.OverLimit || r.Reason != "CapacityExceeded" {
		t.Fatal("an ambiguous port appended a result beyond the choice budget")
	}
}

func TestPendingReferencesUseKnownSelectors(t *testing.T) {
	r := fixture()
	r.Service.Status.LoadBalancer.Ingress = nil
	group := map[api.GroupName]bool{"public": true}
	check := func(gateway, public bool) {
		t.Helper()
		if r.References(true, nil) != gateway || r.References(false, group) != public {
			t.Fatalf("expected gateway=%t public=%t", gateway, public)
		}
	}
	// Neither rule alone matches the inferred TCP/443 listener.
	a, b := r.Gateway.Spec.Policies[0], r.Gateway.Spec.Policies[0]
	a.AllowedProtocols = []string{"UDP"}
	b.AllowedServicePorts = []intstr.IntOrString{intstr.FromInt(80)}
	r.Gateway.Spec.Policies = []api.Policy{a, b}
	check(false, false)
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"TCP"}
	check(true, true)
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"fd92::/64"}
	check(false, false)
	r.Service = nil
	check(true, true) // The second rule now has an unknown Service port.
	missing := api.GroupName("absent")
	r.App.Spec.Mappings[0].ExternalIPGroupRefs = &api.GroupRefs{IPv4: &missing}
	check(true, false)
	r.Gateway.Spec.Policies[1].AllowedExternalIPGroups = []string{"public"}
	check(false, false)
}

func TestReferenceModePerVIPWithoutIdentity(t *testing.T) {
	r := dualRequest()
	r.App.Spec.Mappings[0].Families = []api.Family{"IPv6"}
	r.Gateway.Status.ExternalIPGroups = nil
	r.Gateway.Spec.IPv6.Rules = append(r.Gateway.Spec.IPv6.Rules, api.IPv6Rule{CIDRs: []api.Name{"fd93::/64"}, Mode: "Firewall"})
	r.Service.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "fd93::1"}, {IP: "fd92::1"}}
	group := map[api.GroupName]bool{"six": true}
	rule := &r.Gateway.Spec.Policies[0]
	rule.AllowedModes = []string{"*"}
	rule.AllowedVIPCIDRs = []api.Name{"fd93::/64"}
	if !r.References(true, nil) || r.References(false, group) {
		t.Fatal("only the Firewall VIP is authorized")
	}
	rule.AllowedVIPCIDRs = append(rule.AllowedVIPCIDRs, "fd92::/64")
	r.Resolve()
	if r.Choices[0].Reason != "IdentityUnknown" || !r.References(false, group) {
		t.Fatal("an authorized DNAT VIP must protect the group before identity resolution")
	}
	r.Gateway.Spec.ExternalIPGroups[1].Mode = "Dynamic"
	r.Resolve()
	if len(r.Choices[0].Options) != 0 || !r.References(false, group) {
		t.Fatal("reference scope must not confer write eligibility")
	}
}

func TestPortMismatchIsIndependentOfServiceRead(t *testing.T) {
	r := fixture()
	r.Resolve()
	v := r.Choices[0].Options[0]
	r.Service, r.Choices, r.Reason = nil, nil, "ServiceUnknown"
	ports := intstr.FromString("443,444")
	r.App.Spec.Mappings[0].ServicePorts = &ports
	in := Input{Gateway: r.Gateway, Requests: []Request{r}}
	if r.References(true, nil) || in.uncertainConflict(v) || !in.Invalid(r, prior(v)) {
		t.Fatal("a declared count mismatch cannot retain or compete for the old slot")
	}
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{ExternalPorts: r.App.Spec.Mappings[0].ExternalPorts})
	if !r.References(true, nil) || !in.uncertainConflict(v) || in.Invalid(r, prior(v)) {
		t.Fatal("another possible declaration still protects the slot")
	}
}
