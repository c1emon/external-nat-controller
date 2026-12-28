package mapping

import (
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func dualRequest() Request {
	r := mixedRequest()
	r.Policy.Families = []api.Family{"IPv4", "IPv6"}
	port := intstr.FromInt(56301)
	r.App.Spec.Mappings[0] = api.MappingGroup{ServicePorts: &port}
	for i := range r.Service.Spec.Ports {
		r.Service.Spec.Ports[i].Port = 56301
	}
	r.Service.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "fd92::40"}, {IP: "10.92.0.40"}}
	g := r.Gateway
	g.Spec.ExternalIPGroups[0].Addresses = []api.Name{"10.40.0.2"}
	g.Spec.ExternalIPGroups = append(g.Spec.ExternalIPGroups, api.ExternalIPGroup{Name: "six", Family: "IPv6", Addresses: []api.Name{"fd40::2"}})
	g.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{CIDRs: []api.Name{"fd92::/64"}, Mode: "DNAT"}}}
	g.Status.ExternalIPGroups = append(g.Status.ExternalIPGroups, api.GroupIdentity{Name: "six", GroupID: "2"})
	g.Status.GatewayUID, g.Status.ConfirmedBy = "g", "ok"
	r.Resolve()
	return r
}

func TestDualStackSelection(t *testing.T) {
	r := dualRequest()
	if len(r.Choices) != 4 {
		t.Fatal("expected four slots")
	}
	ids := map[string]bool{}
	for i, ch := range r.Choices {
		if len(ch.Options) != 1 {
			t.Fatal("not a unique candidate", ch.Reason)
		}
		m := ch.Options[0].Mapping
		if !m.Valid() || m.Protocol != []string{"TCP", "UDP"}[i/2] || m.Family != []string{"IPv4", "IPv6"}[i%2] ||
			ch.Family != m.Family || ch.Protocol != m.Protocol || m.TargetPort != 56301 || m.ExternalPort != 56301 || ids[m.MappingID] {
			t.Fatal("wrong listener", i)
		}
		ids[m.MappingID] = true
	}
	six := r.Choices[3].Options[0]
	in := Input{Gateway: r.Gateway}
	r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "::ffff:10.92.0.40"}, core.LoadBalancerIngress{IP: "fd92::40%wan"}, core.LoadBalancerIngress{IP: "FD92:0::40"})
	errText := "failed"
	r.Service.Status.LoadBalancer.Ingress[3].Ports = []core.PortStatus{{Port: 56301, Protocol: "TCP", Error: &errText}}
	r.Service.Status.LoadBalancer.Ingress[4].Ports = []core.PortStatus{{Port: 56301, Protocol: "UDP", Error: &errText}}
	r.Gateway.Spec.ExternalIPGroups[1].Addresses[0] = "FD40:0::2"
	r.Resolve()
	for i, ch := range r.Choices {
		if len(ch.Options) != 1 || !ids[ch.Options[0].Mapping.MappingID] || ch.Options[0].PortError != (i == 3) {
			t.Fatal("address spelling, mapped or scoped input changed another slot", i)
		}
	}
	r.Service.Status.LoadBalancer.Ingress = r.Service.Status.LoadBalancer.Ingress[4:]
	r.App.Spec.Mappings[0].IPs = []api.Name{"FD92:0::40"}
	r.Resolve()
	if len(r.Choices) != 2 || in.Invalid(r, prior(six)) || r.Choices[1].Options[0].Mapping.MappingID != six.Mapping.MappingID {
		t.Fatal("explicit equivalent VIP changed identity")
	}
	r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "fd92::41"})
	g := &r.App.Spec.Mappings[0]
	g.IPs = nil
	g.Families = []api.Family{"IPv6"}
	r.Resolve()
	d := map[string]string{}
	for _, v := range r.Choices[0].Options {
		d[v.Mapping.MappingID] = "Allow"
	}
	if _, why := r.Choices[0].Select(d); why != "AmbiguousVIP" || in.Invalid(r, prior(six)) {
		t.Fatal("ambiguity must suspend selection without revoking the original")
	}
}

func TestIPv6ModeAndDisclosure(t *testing.T) {
	r := dualRequest()
	v4, v6 := r.Choices[0].Options[0], r.Choices[1].Options[0]
	in := Input{Gateway: r.Gateway}
	rule := &r.Gateway.Spec.IPv6.Rules[0]
	rule.CIDRs = []api.Name{"fd93::/64"}
	r.Resolve()
	if r.Choices[1].Reason != "NoMatchingMode" || len(r.Choices[1].Options) != 0 || !in.Invalid(r, prior(v6)) || in.Invalid(r, prior(v4)) {
		t.Fatal("mode loss must revoke only IPv6")
	}
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"10.92.0.0/24"}
	r.Resolve()
	if ch := r.Choices[1]; ch.Reason != "Denied" || ch.Family != "" || ch.Protocol != "" || len(ch.Options) > 0 {
		t.Fatal("denied mode leaked details")
	}
	rule.CIDRs = []api.Name{"fd92::/64"}
	rule.Mode = "Firewall"
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"*"}
	r.Resolve()
	if r.Choices[1].Reason != "Denied" || !in.Invalid(r, prior(v6)) {
		t.Fatal("DNAT permission does not grant Firewall")
	}
	r.Gateway.Spec.Policies[0].AllowedModes = []string{"*"}
	r.Resolve()
	if r.Choices[1].Reason != "FirewallAddressIneligible" || len(r.Choices[1].Options) != 0 {
		t.Fatal("Firewall must not fall back to DNAT")
	}
	rule.Mode = "DNAT"
	bad := api.GroupName("public")
	r.App.Spec.Mappings[0].ExternalIPGroupRefs = &api.GroupRefs{IPv6: &bad}
	r.Resolve()
	if r.Choices[1].Reason != "WaitingGroup" || len(r.Choices[1].Options) != 0 || !in.Invalid(r, prior(v6)) || in.Invalid(r, prior(v4)) {
		t.Fatal("cross-family group must not fall back")
	}
	bad = "missing"
	r.Resolve()
	if r.Choices[1].Reason != "WaitingGroup" || !in.Invalid(r, prior(v6)) {
		t.Fatal("missing replacement left the old group in use")
	}
	r.Gateway.Spec.Policies[0].AllowedNamespaces = []api.Name{"another"}
	r.Resolve()
	if ch := r.Choices[1]; ch.Reason != "Denied" || ch.Family != "" || ch.Protocol != "" {
		t.Fatal("unauthorized caller distinguished a missing DNAT group")
	}
}

func TestIndependentFamilyCleanup(t *testing.T) {
	r := dualRequest()
	v4, v6 := r.Choices[0].Options[0], r.Choices[1].Options[0]
	in := Input{Current: true, Gateway: r.Gateway, Old: []Prior{prior(v6)}, Facts: Facts{Revision: "11", Decisions: map[string]string{v4.Mapping.MappingID: "Allow"}}}
	r.Policy.Families = []api.Family{"IPv4"}
	r.Resolve()
	in.Requests = []Request{r}
	if p := in.Plans(); p[0].Action != Cleanup || p[1].Action != Add {
		t.Fatal("removing IPv6 blocked the IPv4 port")
	}
	in.Requests[0].Reason = "ServiceUnknown"
	if in.uncertainConflict(v6) || !in.uncertainConflict(v4) {
		t.Fatal("default family leaked into another family")
	}
	r.App.Spec.Mappings[0].IPs = []api.Name{"FD92:0::40"}
	if in.uncertainConflict(v4) || !in.uncertainConflict(v6) {
		t.Fatal("explicit family conflict")
	}
	r.Resolve()
	in.Requests[0] = r
	in.Facts.Decisions[v6.Mapping.MappingID] = "Allow"
	in.Old[0].Cleaning = true
	in.Old[0].Mapping.MappingID = "old"
	in.Old[0].Intent.Mapping = in.Old[0].Mapping
	if p := in.Plans(); p[1].Reason != "CleanupPending" || !slices.Contains(p[1].Depends, "old") {
		t.Fatal("same-family replacement bypassed cleanup")
	}
}

func TestServiceUnknownWithdrawal(t *testing.T) {
	r := dualRequest()
	in := Input{Gateway: r.Gateway, Current: true}
	for _, ch := range r.Choices {
		in.Old = append(in.Old, prior(ch.Options[0]))
	}
	r.Service, r.Choices, r.Reason = nil, nil, "ServiceUnknown"
	in.Requests = []Request{r}
	check := func(want ...string) {
		t.Helper()
		plans := in.Plans()
		for i, action := range want {
			if plans[i].Action != action {
				t.Errorf("slot %d: got %v, want %v", i, plans[i].Action, action)
			}
		}
	}
	// TCP4, TCP6, UDP4, UDP6. An implicit protocol still depends on the Service.
	check(Keep, Keep, Keep, Keep)
	g := &r.App.Spec.Mappings[0]
	g.Protocols = []api.Protocol{"TCP"}
	check(Keep, Keep, Cleanup, Cleanup)
	g.Protocols, g.Families = nil, []api.Family{"IPv4"}
	check(Keep, Cleanup, Keep, Cleanup)
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{
		IPs: []api.Name{"FD92:0::40"}, Protocols: []api.Protocol{"UDP"}, ServicePorts: g.ServicePorts,
	})
	check(Keep, Cleanup, Keep, Keep)
}

func TestServiceUnknownExplicitConflict(t *testing.T) {
	r := dualRequest()
	udp := r.Choices[3].Options[0]
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"fd92::/64", "10.92.0.0/24"}
	r.Gateway.Spec.IPv6.Rules[0].CIDRs = []api.Name{"fd00::/8"}
	r.Service, r.Choices, r.Reason = nil, nil, "ServiceUnknown"
	in := Input{Gateway: r.Gateway, Requests: []Request{r}}
	g := &r.App.Spec.Mappings[0]
	g.Protocols = []api.Protocol{"UDP"}
	g.IPs = []api.Name{"fd99::1", "10.92.0.40"}
	if in.uncertainConflict(udp) {
		t.Fatal("a denied IPv6 VIP and an authorized IPv4 VIP cannot block IPv6")
	}
	g.IPs = append(g.IPs, "fd92::41")
	if !in.uncertainConflict(udp) {
		t.Fatal("authorized alternative still competes on the external port")
	}
	port := intstr.FromInt(56302)
	g.ExternalPorts = &port
	if in.uncertainConflict(udp) {
		t.Fatal("other VIP on another external port cannot block this target")
	}
	g.IPs = append(g.IPs, "FD92:0::40")
	if !in.uncertainConflict(udp) {
		t.Fatal("same target still competes despite different external ports")
	}
}

func TestEquivalentIPv6Evidence(t *testing.T) {
	in, o := view()
	owner, m := identity()
	in.Mapping, _ = Identify(owner, m)
	in.MappingVersion = "12"
	d := &o.Mappings[0]
	d.Mapping = in.Mapping
	d.Mapping.ExternalAddress = "2001:0db8::2"
	d.Mapping.TargetAddress = "FD00:0::1"
	d.Endpoints[0].Address = d.Mapping.ExternalAddress
	d.Endpoints[0].Runtime.Result = "Mismatch"
	if !collision(Candidate{Mapping: in.Mapping}, Candidate{Mapping: d.Mapping}) || !deviationConflict(gateway.Deviation{Address: &d.Mapping.ExternalAddress, TargetAddress: &d.Mapping.TargetAddress}, in.Mapping) {
		t.Fatal("equivalent address bypassed conflict")
	}
	if h := Contrary(in, o, Evidence{}).History(); len(h) != 1 || h[0].Runtime != No {
		t.Fatal("equivalent endpoint lost negative evidence")
	}
}
