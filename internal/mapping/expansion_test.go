package mapping

import (
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func portList(s string) *intstr.IntOrString {
	v := intstr.FromString(s)
	return &v
}

func multiAddressRequest() Request {
	r := fixture()
	r.Gateway.Status.ConfirmedBy, r.Gateway.Status.GatewayUID = "ok", "g"
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = []api.Name{"203.0.113.10", "203.0.113.11"}
	r.Resolve()
	return r
}

func TestOrderedPairsAndLocalFailures(t *testing.T) {
	r := multiAddressRequest()
	g := &r.App.Spec.Mappings[0]
	g.ServicePorts, g.ExternalPorts = portList("443,80-82,65535"), portList("8443,9000,9001-9002,65535")
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"*"}
	r.Gateway.Spec.Policies[0].AllowedExternalPorts = []intstr.IntOrString{*portList("1-8999"), *portList("9001-65535")}
	r.Service.Spec.Ports = append(r.Service.Spec.Ports,
		core.ServicePort{Port: 443, Protocol: "UDP"}, core.ServicePort{Port: 80, Protocol: "TCP"},
		core.ServicePort{Port: 82, Protocol: "UDP"}, core.ServicePort{Port: 65535, Protocol: "SCTP"})
	r.Resolve()
	if len(r.Choices) != 9 || r.LogicalCount != 9 {
		t.Fatal("expected two members each for three authorized pairs and three failed slots", len(r.Choices), r.LogicalCount)
	}
	want := []struct {
		service, external uint16
		protocol, reason  string
	}{
		{443, 8443, "TCP", ""}, {443, 8443, "TCP", ""},
		{443, 8443, "UDP", ""}, {443, 8443, "UDP", ""},
		{80, 9000, "", "Denied"}, {81, 9001, "", "MissingPort"},
		{82, 9002, "UDP", ""}, {82, 9002, "UDP", ""}, {65535, 65535, "", "UnsupportedFeature"},
	}
	ids := map[string]bool{}
	for i, c := range r.Choices {
		w := want[i]
		if c.TargetPort != w.service || c.ExternalPort != w.external || c.Protocol != w.protocol || c.Reason != w.reason {
			t.Fatalf("choice %d got %d/%d %q %q", i, c.TargetPort, c.ExternalPort, c.Protocol, c.Reason)
		}
		if w.reason != "" {
			if len(c.Options) != 0 || c.ExternalAddress != "" || c.TargetAddress != "" {
				t.Fatal("failed request exposed an inferred address")
			}
			continue
		}
		m := c.Options[0].Mapping
		if ids[m.MappingID] || m.ExternalAddress != c.ExternalAddress || m.TargetAddress != c.TargetAddress || m.TargetPort != c.TargetPort || m.ExternalPort != c.ExternalPort {
			t.Fatal("address or identity mismatch")
		}
		ids[m.MappingID] = true
	}
	g.ServicePorts, g.ExternalPorts = portList("443,80,81,82,65535"), portList("8443,9000-9002,65535")
	slices.Reverse(r.Gateway.Spec.ExternalIPGroups[0].Addresses)
	r.Resolve()
	for _, c := range r.Choices {
		for _, o := range c.Options {
			if !ids[o.Mapping.MappingID] {
				t.Fatal("equivalent list or reordered members changed an ID")
			}
		}
	}
	g.ExternalPorts = nil
	r.Resolve()
	for _, c := range r.Choices {
		if c.ExternalPort != c.TargetPort {
			t.Fatal("omitted externalPorts did not copy the whole list")
		}
	}
}

func TestHealthBlocksSharedVIPSelection(t *testing.T) {
	r := multiAddressRequest()
	r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "192.0.2.2"})
	r.Resolve()
	in := Input{Gateway: r.Gateway, Current: true, Requests: []Request{r}, Facts: Facts{Revision: "1"}}
	for _, reason := range []string{"GatewayHealthUnknown", "GatewayHealthDegraded", "ProtectionUnknown"} {
		in.Facts.Reason = reason
		plans := in.Plans()
		if len(plans) != 2 {
			t.Fatal("lost static members")
		}
		for _, p := range plans {
			if p.Reason != reason || p.Action != Wait || p.Selected {
				t.Fatalf("unresolved VIP selection lost %s", reason)
			}
		}
	}
}

func TestMemberSelectionSharesOneVIP(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		r := multiAddressRequest()
		r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "192.0.2.2"})
		if reverse {
			slices.Reverse(r.Service.Status.LoadBalancer.Ingress)
			slices.Reverse(r.Gateway.Spec.ExternalIPGroups[0].Addresses)
		}
		r.Resolve()
		if len(r.Choices) != 2 || r.LogicalCount != 2 || len(r.Choices[0].Options) != 2 || len(r.Choices[1].Options) != 2 {
			t.Fatal("VIP alternatives consumed result slots")
		}
		in := Input{Gateway: r.Gateway, Current: true, Requests: []Request{r}, Facts: Facts{Revision: "1", Decisions: map[string]string{}}}
		for i, c := range r.Choices {
			in.Facts.Decisions[c.Options[i].Mapping.MappingID] = "Allow"
			in.Facts.Decisions[c.Options[1-i].Mapping.MappingID] = "Deny"
		}
		for _, p := range in.Plans() {
			if p.Reason != "AmbiguousVIP" || p.Action == Add {
				t.Fatal("split a family selection between VIPs")
			}
		}
		in.Facts.Decisions[r.Choices[1].Options[1].Mapping.MappingID] = "Deny"
		if p := in.Plans(); p[0].Action != Add || p[1].Reason != "Denied" {
			t.Fatal("one member's local refusal disabled its permitted neighbour")
		}
		in.Old = []Prior{prior(r.Choices[1].Options[1])}
		if p := in.Plans(); p[0].Action != Keep || p[1].Action == Add || p[2].Action == Add {
			t.Fatal("local denial redirected a sibling away from its retained VIP")
		}
		in.Old = nil
		r.App.Spec.Mappings[0].IPs = []api.Name{"192.0.2.2", "192.0.2.1"}
		r.Resolve()
		if len(r.Choices) != 4 || r.Choices[0].TargetAddress != "192.0.2.2" || r.Choices[3].TargetAddress != "192.0.2.1" {
			t.Fatal("explicit IPs must be independent")
		}
	}
}

func TestDirectAlternativeNotMultipliedByStaticMembers(t *testing.T) {
	r := firewallRequest()
	r.Policy.Limit = 1
	r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP"}
	r.Gateway.Spec.ExternalIPGroups[1].Addresses = []api.Name{"fd40::2", "fd40::3"}
	r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "fd92::40"})
	for range 2 {
		r.Resolve()
		if r.LogicalCount != 1 || !r.CountLowerBound || r.OverLimit {
			t.Fatal("admission must allow a possible single Direct result")
		}
		f := Facts{Revision: "1", Decisions: map[string]string{}, Capabilities: gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{
			{Family: "IPv6", Mode: "Firewall", AddressType: "Direct", Protocol: "TCP"},
		}}}
		for _, ch := range r.Choices {
			for _, c := range ch.Options {
				f.Decisions[c.Mapping.MappingID] = "Allow"
			}
		}
		in := Input{Current: true, Gateway: r.Gateway, Requests: []Request{r}, Facts: f}
		plans := in.Plans()
		if len(plans) != 1 || plans[0].Action != Add || plans[0].Mapping.Mode != "Firewall" {
			t.Fatal("Direct selected per DNAT member")
		}
		if got := r.WithPlanCounts(plans); got.LogicalCount != 1 || got.CountLowerBound || got.OverLimit {
			t.Fatal("selected Direct result should occupy one slot")
		}
		in.Facts.Capabilities.Profiles = []gateway.Profile{{Family: "IPv6", Mode: "DNAT", AddressType: "Static", Protocol: "TCP"}}
		plans = in.Plans()
		if got := r.WithPlanCounts(plans); got.LogicalCount != 2 || got.CountLowerBound || !got.OverLimit || len(plans) != 2 || plans[0].Reason != "CapacityExceeded" || plans[1].Reason != "CapacityExceeded" {
			t.Fatal("late DNAT expansion bypassed the limit")
		}
		in.Facts.Capabilities.Profiles = append(in.Facts.Capabilities.Profiles, gateway.Profile{Family: "IPv6", Mode: "Firewall", AddressType: "Direct", Protocol: "TCP"})
		plans = in.Plans()
		if got := r.WithPlanCounts(plans); got.LogicalCount != 1 || !got.CountLowerBound || len(plans) != 1 || plans[0].Reason != "AmbiguousVIP" {
			t.Fatal("ambiguous mode should retain one unresolved position")
		}
		slices.Reverse(r.Service.Status.LoadBalancer.Ingress)
	}
}

func TestLimitsAndIndependentOldRecords(t *testing.T) {
	r := multiAddressRequest()
	old := r.Choices[1].Options[0]
	g := &r.App.Spec.Mappings[0]
	g.ServicePorts, g.ExternalPorts = portList("1-256,443"), portList("1-256,8443")
	r.Resolve()
	if !r.OverLimit || r.CountLowerBound || r.LogicalCount != 258 || len(r.Choices) != 258 {
		t.Fatal("did not count all failed slots and both static addresses")
	}
	in := Input{Gateway: r.Gateway, Current: true, Requests: []Request{r}, Old: []Prior{prior(old)}, Facts: Facts{Revision: "1", Decisions: map[string]string{}}}
	for _, c := range r.Choices {
		for _, o := range c.Options {
			in.Facts.Decisions[o.Mapping.MappingID] = "Allow"
		}
	}
	if plans := in.Plans(); plans[0].Action != Keep || plans[257].Reason != "CapacityExceeded" || plans[258].Reason != "Existing" {
		t.Fatal("a policy cap chose a prefix or evicted a legal record at the end")
	}
	g.ServicePorts, g.ExternalPorts = portList("1-65535,443"), portList("1-65535,8443")
	r.Resolve()
	if len(r.Choices) != 0 || !r.CountLowerBound || r.LogicalCount < 65536 || r.Reason != "CapacityExceeded" || in.Invalid(r, prior(old)) {
		t.Fatal("hard cap lost the old pair or produced a prefix")
	}
	if c, ok := r.AuthorizedChoice(old, ""); !ok || c.ExternalAddress != old.Mapping.ExternalAddress || c.TargetPort != 443 {
		t.Fatal("could not project an authorized old entry outside the expansion budget")
	}
	g.ExternalPorts = portList("1-65535,8444")
	r.Resolve()
	if _, ok := r.AuthorizedChoice(old, ""); ok || !in.Invalid(r, prior(old)) {
		t.Fatal("same port numbers at different positions retained the old pair")
	}
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{ExternalPorts: portList("8443")})
	r.Resolve()
	if in.Invalid(r, prior(old)) {
		t.Fatal("ignored a valid sibling after a large range")
	}
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = r.Gateway.Spec.ExternalIPGroups[0].Addresses[:1]
	r.Resolve()
	if _, ok := r.AuthorizedChoice(old, ""); ok || in.invalid(r, prior(old)) != "MemberRemoved" {
		t.Fatal("a cap masked member removal")
	}
}

func TestMismatchedGroupAndMissingTargets(t *testing.T) {
	r := multiAddressRequest()
	a, b := r.Choices[0].Options[0], r.Choices[1].Options[0]
	r.App.Spec.Mappings = append([]api.MappingGroup{{ServicePorts: portList("1-65535"), ExternalPorts: portList("8443")}}, r.App.Spec.Mappings...)
	r.Resolve()
	if r.OverLimit || r.LogicalCount != 3 || len(r.Choices) != 3 || r.Choices[0].Reason != "PortCountMismatch" {
		t.Fatal("mismatched group displaced an unrelated request")
	}
	r.Service.Status.LoadBalancer.Ingress = nil
	r.Resolve()
	if r.LogicalCount != 2 || len(r.Choices) != 2 || !r.Choices[1].MissingTarget(r.Gateway, a) || !r.Choices[1].MissingTarget(r.Gateway, b) {
		t.Fatal("missing VIP must have one visible placeholder and retain both authorized cleanup links")
	}
	r.Gateway.Spec.Policies = nil
	if r.Choices[1].MissingTarget(r.Gateway, a) {
		t.Fatal("revoked gateway disclosed missing VIP cleanup")
	}
}

func TestReferenceAndUnknownConflictUsePairedRuns(t *testing.T) {
	r := multiAddressRequest()
	old := r.Choices[0].Options[0]
	g := &r.App.Spec.Mappings[0]
	g.ServicePorts, g.ExternalPorts = portList("441-443,65535"), portList("8441,8442-8443,65535")
	rule := &r.Gateway.Spec.Policies[0]
	rule.AllowedServicePorts = []intstr.IntOrString{*portList("443")}
	rule.AllowedExternalPorts = []intstr.IntOrString{*portList("8441-8442")}
	if r.References(true, nil) {
		t.Fatal("combined two unrelated positions")
	}
	rule.AllowedExternalPorts = []intstr.IntOrString{*portList("8443")}
	rule.AllowedProtocols = []string{"UDP"}
	if r.References(true, nil) {
		t.Fatal("ignored a known listener protocol")
	}
	r.Service, r.Choices, r.Reason = nil, nil, "ServiceUnknown"
	rule.AllowedProtocols = []string{"TCP"}
	in := Input{Gateway: r.Gateway, Requests: []Request{r}}
	if !r.References(false, map[api.GroupName]bool{"public": true}) || !in.uncertainConflict(old) || in.Invalid(r, prior(old)) {
		t.Fatal("missing Service discarded a compatible pair")
	}
	g.ExternalPorts = portList("8441,8443,8442,65535")
	if r.References(true, nil) || in.uncertainConflict(old) || !in.Invalid(r, prior(old)) {
		t.Fatal("stale pair retained after reordering")
	}
	g.ExternalPorts, g.ServicePorts = nil, nil
	if r.References(true, nil) || in.uncertainConflict(old) || !in.Invalid(r, prior(old)) {
		t.Fatal("omitted ports cannot combine different allowed numbers")
	}
}
