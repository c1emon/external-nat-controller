package mapping

import (
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func firewallRequest() Request {
	r := dualRequest()
	r.App.Spec.Mappings[0].Families = []api.Family{"IPv6"}
	r.Gateway.Spec.Policies[0].AllowedModes = []string{"Firewall", "DNAT"}
	r.Gateway.Spec.IPv6.Rules = append(r.Gateway.Spec.IPv6.Rules, api.IPv6Rule{CIDRs: []api.Name{"2600::/64"}, Mode: "Firewall"})
	r.Service.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "2600::40"}}
	r.Resolve()
	return r
}

func TestFirewallResolution(t *testing.T) {
	r := firewallRequest()
	group := api.GroupName("six")
	if !r.References(true, nil) || r.References(false, map[api.GroupName]bool{group: true}) {
		t.Fatal("Direct must only protect the gateway")
	}
	tcp, udp := r.Choices[0].Options[0], r.Choices[1].Options[0]
	for _, c := range []Candidate{tcp, udp} {
		m := c.Mapping
		if !m.Valid() || m.Mode != "Firewall" || m.AddressType != "Direct" || c.Group != "" || c.Owner.GroupID != "" ||
			m.ExternalAddress != "2600::40" || m.ExternalPort != 56301 || tcp.Mapping.MappingID == udp.Mapping.MappingID {
			t.Fatal("incorrect Direct identity", m.Protocol)
		}
	}
	r.Gateway.Spec.ExternalIPGroups, r.Gateway.Status.ExternalIPGroups = nil, nil
	r.Gateway.Spec.Policies[0].AllowedExternalIPGroups = nil
	r.Service.Status.LoadBalancer.Ingress[0].IP = "2600:0:0:0:0:0:0:40"
	r.Resolve()
	if r.Choices[0].Options[0] != tcp || r.Choices[1].Options[0] != udp {
		t.Fatal("DNAT groups or IPv6 spelling changed Direct")
	}
	in := Input{Gateway: r.Gateway}
	check := func(want string) {
		t.Helper()
		r.Resolve()
		if ch := r.Choices[0]; ch.Reason != want || len(ch.Options) != 0 || !in.Invalid(r, prior(tcp)) {
			t.Fatalf("wanted %s and withdrawal, got %s", want, ch.Reason)
		}
	}
	g := &r.App.Spec.Mappings[0]
	g.ExternalIPGroupRefs = &api.GroupRefs{IPv6: &group}
	check("FirewallGroupForbidden")
	g.ExternalIPGroupRefs = nil
	other := intstr.FromInt(8443)
	g.ExternalPorts = &other
	check("FirewallPortMismatch")
	r.Gateway.Spec.Policies[0].AllowedModes = []string{"DNAT"}
	g.Families = nil
	r.Policy.Families = []api.Family{"IPv6"}
	check("Denied")
	if r.Choices[0].Family != "" || r.Choices[0].Protocol != "" {
		t.Fatal("mode mismatch leaked denied dimensions")
	}
}

func TestFirewallInvalidation(t *testing.T) {
	for reason, change := range map[string]func(*Request){
		"ServiceChanged": func(r *Request) { r.Service.UID = "recreated" },
		"TargetRemoved":  func(r *Request) { r.Service.Status.LoadBalancer.Ingress = nil },
		"PortRemoved":    func(r *Request) { r.Service.Spec.Ports = r.Service.Spec.Ports[1:] },
		"Revoked":        func(r *Request) { r.Gateway.Spec.Policies = nil },
		"ModeChanged":    func(r *Request) { r.Gateway.Spec.IPv6.Rules[1].Mode = "DNAT" },
	} {
		r := firewallRequest()
		old := prior(r.Choices[0].Options[0])
		change(&r)
		r.Resolve()
		in := Input{Gateway: r.Gateway}
		if got := in.invalid(r, old); got != reason {
			t.Errorf("got %s, want %s", got, reason)
		}
		if reason == "TargetRemoved" {
			if !r.Choices[0].MissingTarget(r.Gateway, old.Candidate) || r.Choices[1].MissingTarget(r.Gateway, old.Candidate) {
				t.Fatal("missing VIP lost protocol-specific cleanup")
			}
			r.Gateway.Spec.Policies = nil
			if r.Choices[0].MissingTarget(r.Gateway, old.Candidate) {
				t.Fatal("revoked cleanup disclosed")
			}
		}
	}
}

func TestFirewallMixedChoices(t *testing.T) {
	r := firewallRequest()
	r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "fd92::40"})
	r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP"}
	r.Resolve()
	direct, dnat := r.Choices[0].Options[0], r.Choices[0].Options[1]
	wall := gateway.Profile{Family: "IPv6", Mode: "Firewall", Protocol: "TCP", AddressType: "Direct"}
	nat := gateway.Profile{Family: "IPv6", Mode: "DNAT", Protocol: "TCP", AddressType: "Static"}
	for range 2 {
		slices.Reverse(r.Service.Status.LoadBalancer.Ingress)
		r.Resolve()
		f := Facts{Revision: "1", Decisions: map[string]string{direct.Mapping.MappingID: "Allow", dnat.Mapping.MappingID: "Allow"},
			Capabilities: gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{wall, nat}}}
		in := Input{Current: true, Gateway: r.Gateway, Requests: []Request{r}, Facts: f}
		if p := in.Plans()[0]; p.Reason != "AmbiguousVIP" || p.Action == Add {
			t.Fatal("two feasible VIPs", p.Reason)
		}
		for profile, want := range map[string]Candidate{"Firewall": direct, "DNAT": dnat} {
			in.Facts.Capabilities.Profiles = []gateway.Profile{wall}
			if profile == "DNAT" {
				in.Facts.Capabilities.Profiles = []gateway.Profile{nat}
			}
			if p := in.Plans()[0]; p.Candidate != want || p.Action != Add {
				t.Fatal("profile", profile, p.Reason)
			}
		}
		in.Facts.Capabilities.Profiles = []gateway.Profile{wall, nat}
		delete(in.Facts.Decisions, dnat.Mapping.MappingID)
		if p := in.Plans()[0]; p.Reason != "Unknown" || p.Action == Add {
			t.Fatal("unknown alternative", p.Reason)
		}
		q, _ := InterfaceQuery(dnat.Mapping)
		in.Facts.Interfaces = map[gateway.Query]gateway.Snapshot{q: {Query: q, State: "NotReady"}}
		if p := in.Plans()[0]; p.Reason != "InterfaceNotReady" || p.Action == Add {
			t.Fatal("blocked alternative", p.Reason)
		}
	}
}

func TestFirewallMixedChoiceRetainsPrior(t *testing.T) {
	for _, mode := range []string{"Firewall", "DNAT"} {
		t.Run(mode, func(t *testing.T) {
			r := firewallRequest()
			g := &r.App.Spec.Mappings[0]
			g.Families, g.Protocols = []api.Family{"IPv6", "IPv4"}, []api.Protocol{"TCP"}
			r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress,
				core.LoadBalancerIngress{IP: "fd92::40"}, core.LoadBalancerIngress{IP: "10.92.0.40"})
			r.Resolve()
			old, next := r.Choices[0].Options[0], r.Choices[0].Options[1]
			if old.Mapping.Mode != mode {
				old, next = next, old
			}
			v4 := r.Choices[1].Options[0]
			profile := func(c Candidate) gateway.Profile {
				m := c.Mapping
				return gateway.Profile{Family: m.Family, Mode: m.Mode, Protocol: m.Protocol, AddressType: m.AddressType}
			}
			id := old.Mapping.MappingID
			f := Facts{Revision: "11", Decisions: map[string]string{next.Mapping.MappingID: "Allow", v4.Mapping.MappingID: "Allow"},
				Capabilities: gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{profile(next), profile(v4)}}}
			in := Input{Current: true, Gateway: r.Gateway, Requests: []Request{r}, Old: []Prior{prior(old)}, Facts: f}
			for _, why := range []string{"UnsupportedProfile", "Denied"} {
				if why == "Denied" {
					in.Facts.Capabilities.Profiles = append(in.Facts.Capabilities.Profiles, profile(old))
					in.Facts.Decisions[id] = "Deny"
				}
				plans := in.Plans()
				if p := plans[1]; plans[0].Action != Keep || p.Action != Wait || p.Selected || p.Candidate != old || p.Reason != why {
					t.Errorf("%s lost original identity or authorized a second VIP: %s %s", why, p.Action, p.Reason)
				}
				if plans[2].Action != Add || plans[2].Candidate != v4 {
					t.Fatal("blocked the independent IPv4 choice")
				}
			}
			in.Old[0].Cleaning = true
			if p := in.Plans()[1]; p.Action != Wait || p.Selected || p.Reason != "CleanupPending" || !slices.Contains(p.Depends, id) {
				t.Error("replacement did not wait for cleanup")
			}
			in.Old = nil
			if p := in.Plans()[0]; p.Action != Add || p.Candidate != next {
				t.Fatal("replacement blocked after cleanup")
			}
			g.Families, g.IPs = nil, []api.Name{api.Name(old.Mapping.TargetAddress), api.Name(next.Mapping.TargetAddress)}
			r.Resolve()
			// Only the declaration hint changes when the exact same mapping
			// is written as an explicit IP instead of a family selector.
			next.Source = groupSource(*g)
			in.Requests[0], in.Old = r, []Prior{prior(old)}
			if p := in.Plans()[2]; p.Action != Add || p.Candidate != next {
				t.Fatal("separate explicit IPs treated as alternatives")
			}
		})
	}
}

func TestFirewallFrozenAndUnknown(t *testing.T) {
	r := firewallRequest()
	v := r.Choices[0].Options[0]
	in := Input{Current: true, Gateway: r.Gateway, Requests: []Request{r}, Facts: Facts{Revision: "1", Decisions: map[string]string{v.Mapping.MappingID: "Allow"}}}
	for _, scope := range []string{"six", "Firewall", "*"} {
		r.Gateway.Status.Frozen = []string{scope}
		if p := in.Plans()[0]; (p.Action == Add) != (scope == "six") {
			t.Fatal("freeze", scope, p.Reason)
		}
	}
	in.Old = []Prior{prior(v)}
	if p := in.Plans(); p[0].Action != Keep || p[1].Reason != "Existing" {
		t.Fatal("freeze revoked existing mapping")
	}
	r.Gateway.Status.Frozen = nil
	r.Service, r.Choices, r.Reason = nil, nil, "ServiceUnknown"
	in.Requests = []Request{r}
	if !in.uncertainConflict(v) || in.Invalid(r, prior(v)) {
		t.Fatal("missing Service lost Direct risk")
	}
	r.App.Spec.Mappings[0].IPs = []api.Name{"2600::41"}
	r.App.Spec.Mappings[0].Families = nil
	if in.uncertainConflict(v) || !in.Invalid(r, prior(v)) {
		t.Fatal("unrelated VIP still competes")
	}
	r.App.Spec.Mappings[0].IPs = []api.Name{"2600::40"}
	group := api.GroupName("six")
	r.App.Spec.Mappings[0].ExternalIPGroupRefs = &api.GroupRefs{IPv6: &group}
	if in.uncertainConflict(v) || !in.Invalid(r, prior(v)) {
		t.Fatal("explicit group must disqualify Direct")
	}
}

func TestFirewallSwitchDoesNotTranslate8443To443(t *testing.T) {
	r := firewallRequest()
	service, external := intstr.FromInt(443), intstr.FromInt(8443)
	g := &r.App.Spec.Mappings[0]
	g.ServicePorts, g.ExternalPorts, g.Protocols = &service, &external, []api.Protocol{"TCP"}
	r.Service.Spec.Ports[0].Port = 443
	rule := &r.Gateway.Spec.IPv6.Rules[1]
	rule.Mode = "DNAT"
	r.Resolve()
	old := r.Choices[0].Options[0]
	q, _ := InterfaceQuery(old.Mapping)
	in := Input{Gateway: r.Gateway, Current: true, Requests: []Request{r}, Old: []Prior{prior(old)}, Facts: Facts{
		Revision: "10", Decisions: map[string]string{old.Mapping.MappingID: "Allow"},
		Interfaces: map[gateway.Query]gateway.Snapshot{q: {Query: q, State: "Ready", Addresses: []gateway.Address{{Address: old.Mapping.ExternalAddress, State: "Available"}}}},
		Capabilities: gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{
			{Family: "IPv6", Mode: "DNAT", Protocol: "TCP", AddressType: "Static"},
			{Family: "IPv6", Mode: "Firewall", Protocol: "TCP", AddressType: "Direct"},
		}},
	}}
	if p := in.Plans()[1]; p.Reason != "Existing" || !p.Selected || p.Mapping.Mode != "DNAT" || p.Mapping.ExternalPort != 8443 || p.Mapping.TargetPort != 443 {
		t.Fatal("expected an accepted DNAT mapping from 8443 to 443")
	}
	checkBlocked := func(reason string) []Plan {
		t.Helper()
		in.Requests[0].Resolve()
		plans := in.Plans()
		if len(plans) != len(in.Old)+1 {
			t.Fatal("expected one decision for the current request")
		}
		if p := plans[len(in.Old)]; p.Action != Wait || p.Selected || p.Reason != reason {
			t.Fatalf("wanted %s without a new mapping, got %s %s", reason, p.Action, p.Reason)
		}
		if reason == "FirewallPortMismatch" && len(in.Requests[0].Choices[0].Options) != 0 {
			t.Fatal("port mismatch produced a device check candidate")
		}
		return plans
	}
	rule.Mode = "Firewall"
	if p := checkBlocked("FirewallPortMismatch")[0]; p.Action != Cleanup || p.Reason != "ModeChanged" || p.Candidate != old {
		t.Fatal("switch did not revoke the original DNAT mapping")
	}
	in.Old = nil
	checkBlocked("FirewallPortMismatch")

	g.ExternalPorts = nil
	r.Gateway.Spec.Policies[0].AllowedModes = []string{"DNAT"}
	checkBlocked("Denied")
	r.Gateway.Spec.Policies[0].AllowedModes = []string{"Firewall"}
	checkBlocked("Unknown") // The old DNAT Allow cannot authorize Direct.
	direct := in.Requests[0].Choices[0].Options[0].Mapping
	in.Facts.Decisions[direct.MappingID] = "Allow"
	if p := in.Plans()[0]; p.Action != Add || !p.Selected || p.Mapping != direct || direct.AddressType != "Direct" ||
		direct.Mode != "Firewall" || direct.ExternalAddress != old.Mapping.TargetAddress || direct.ExternalPort != 443 || direct.TargetPort != 443 {
		t.Fatal("corrected and independently approved request did not select Direct on VIP port 443")
	}
}

func TestFirewallModeSwitchRequiresCleanup(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		r := firewallRequest()
		r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP"}
		r.Resolve()
		wall := r.Choices[0].Options[0]
		r.Gateway.Spec.IPv6.Rules[1].Mode = "DNAT"
		port := intstr.FromInt(8443)
		r.App.Spec.Mappings[0].ExternalPorts = &port
		r.Resolve()
		dnat := r.Choices[0].Options[0]
		old, next := wall, dnat
		if reverse {
			old, next = dnat, wall
			r.Gateway.Spec.IPv6.Rules[1].Mode = "Firewall"
			r.Resolve()
			if ch := r.Choices[0]; ch.Reason != "FirewallPortMismatch" || !(Input{Gateway: r.Gateway}).Invalid(r, prior(old)) {
				t.Fatal("invalid replacement retained DNAT")
			}
			r.App.Spec.Mappings[0].ExternalPorts = nil
			r.Resolve()
		}
		f := Facts{Revision: "1", Decisions: map[string]string{next.Mapping.MappingID: "Allow"}}
		for _, v := range []Candidate{wall, dnat} {
			m := v.Mapping
			f.Capabilities.Profiles = append(f.Capabilities.Profiles, gateway.Profile{Mode: m.Mode, Family: m.Family, Protocol: m.Protocol, AddressType: m.AddressType, MultipleExternalEntries: []string{"Ports", "Addresses", "Combined"}})
		}
		f.Capabilities.Compatibility = "Full"
		in := Input{Gateway: r.Gateway, Current: true, Old: []Prior{prior(old)}, Requests: []Request{r}, Facts: f}
		if p := in.Plans(); p[0].Reason != "ModeChanged" || p[0].Action != Cleanup || p[1].Reason != "CleanupPending" {
			t.Fatal("replacement bypassed cleanup", p[0].Reason, p[1].Reason)
		}
		r.App.UID = "other"
		r.Resolve()
		in.Requests = []Request{r}
		in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
		if p := in.Plans(); p[1].Reason != "Conflict" || p[1].Action == Add {
			t.Fatal("multiple-entry capability bypassed another applicant's cleanup", p[1].Reason)
		}
		in.Old = nil
		if p := in.Plans()[0]; p.Action != Add || p.Mapping.Mode != next.Mapping.Mode {
			t.Fatal("latest mode not eligible after cleanup", p.Reason)
		}
	}
}
