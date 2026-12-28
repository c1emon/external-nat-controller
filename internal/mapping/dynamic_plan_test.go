package mapping

import (
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
)

func dynamicInput(r Request) Input {
	g := r.Gateway
	g.Status.GatewayUID, g.Status.ConfirmedBy = string(g.UID), "ok"
	for i := range g.Spec.ExternalIPGroups {
		group := &g.Spec.ExternalIPGroups[i]
		group.Mode, group.Addresses = "Dynamic", nil
	}
	g.Spec.ExternalIPGroups[0].Interface = "pppoe"
	r.Resolve()
	f := Facts{Revision: "10", Decisions: map[string]string{}, Capabilities: gateway.Capabilities{Compatibility: "Full"}}
	for _, ch := range r.Choices {
		m := ch.Options[0].Mapping
		f.Decisions[m.MappingID] = "Allow"
		f.Capabilities.Profiles = append(f.Capabilities.Profiles, gateway.Profile{
			Family: m.Family, Mode: "DNAT", AddressType: "Dynamic", Protocol: m.Protocol,
		})
	}
	return Input{Gateway: g, Current: true, Facts: f, Requests: []Request{r}}
}

func TestDynamicDualListeners(t *testing.T) {
	in := dynamicInput(dualRequest())
	r := in.Requests[0]
	if len(r.Choices) != 4 || r.LogicalCount != 4 || r.CountLowerBound {
		t.Fatal("dynamic groups must each use one slot per protocol and family")
	}
	for i, p := range in.Plans() {
		m := p.Mapping
		if p.Action != Add || m.AddressType != "Dynamic" || m.ExternalAddress != "" ||
			m.Interface != []string{"pppoe", "wan"}[i%2] || m.ExternalPort != 56301 {
			t.Fatal("listening without an address must be independent by protocol and family", i, p.Reason)
		}
	}
	old := r.Choices[0].Options[0]
	in.Old = []Prior{prior(old)}
	in.Gateway.Status.Frozen = []string{"public"}
	p := in.Plans()
	if p[0].Action != Keep || p[1].Reason != "Existing" || p[2].Action != Add || p[3].Reason != "Frozen" || p[4].Action != Add {
		t.Fatal("freeze must preserve accepted declarations and block only new covered slots")
	}
	in.Gateway.Status.Frozen = nil
	in.Facts.Decisions[old.Mapping.MappingID] = "Unknown"
	if p := in.Plans(); p[1].Reason != "Unknown" || p[2].Action != Add {
		t.Fatal("unknown IPv4 ownership blocked an unrelated IPv6 listener")
	}
}

func TestDynamicIdentityAndRetainedScope(t *testing.T) {
	in := dynamicInput(fixture())
	r := in.Requests[0]
	c := r.Choices[0].Options[0]
	g := in.Gateway
	g.Spec.Interface = "changed"
	r.Resolve()
	if c != r.Choices[0].Options[0] {
		t.Fatal("unrelated default interface changed explicit binding")
	}
	r.OverLimit, r.Reason = true, "CapacityExceeded"
	if _, ok := r.AuthorizedChoice(c, ""); !ok || in.Invalid(r, prior(c)) {
		t.Fatal("lost authorized retained dynamic candidate")
	}
	r.Service.Status.LoadBalancer.Ingress = nil
	r.Resolve()
	if !r.Choices[0].MissingTarget(g, c) || !in.Invalid(r, prior(c)) {
		t.Fatal("target removal did not associate the cleanup with its original slot")
	}
	g.Spec.Policies[0].AllowedModes = []string{"Firewall"}
	if r.Choices[0].MissingTarget(g, c) {
		t.Fatal("platform revocation disclosed an old dynamic identity")
	}
	for _, change := range []string{"identity", "interface", "mode"} {
		in := dynamicInput(fixture())
		r := in.Requests[0]
		g := in.Gateway
		switch change {
		case "identity":
			g.Status.ExternalIPGroups[0].GroupID = "replacement"
		case "interface":
			g.Spec.ExternalIPGroups[0].Interface = ""
		case "mode":
			g.Spec.ExternalIPGroups[0] = fixture().Gateway.Spec.ExternalIPGroups[0]
		}
		r.Resolve()
		if _, ok := r.AuthorizedChoice(c, ""); ok || !in.Invalid(r, prior(c)) || r.Choices[0].Options[0].Mapping.MappingID == c.Mapping.MappingID {
			t.Fatal("reused a replaced dynamic identity", change)
		}
	}
}

func TestDynamicCompetitors(t *testing.T) {
	in := dynamicInput(fixture())
	a := in.Requests[0].Choices[0].Options[0]
	r := fixture()
	r.App.UID, r.Gateway = "b", in.Gateway
	r.Service.Status.LoadBalancer.Ingress[0].IP = "192.0.2.2"
	r.Resolve()
	b := r.Choices[0].Options[0]
	in.Requests = append(in.Requests, r)
	for _, decision := range []string{"Allow", "Unknown", "Deny"} {
		in.Facts.Decisions[b.Mapping.MappingID] = decision
		p := in.Plans()
		if (p[0].Action == Add) != (decision == "Deny") || p[1].Action == Add {
			t.Fatal("invalid arbitration for competing dynamic port", decision)
		}
	}
	in.Facts.Decisions[b.Mapping.MappingID] = "Allow"
	in.Old = []Prior{prior(a)}
	if p := in.Plans(); p[0].Action != Keep || p[1].Reason != "Existing" || p[2].Reason != "Conflict" {
		t.Fatal("active empty declaration lost priority")
	}
	in.Old = nil
	in.Facts.Observation.Mappings = []gateway.Declaration{{Mapping: a.Mapping}}
	if p := in.Plans(); p[1].Action == Add {
		t.Fatal("unattributed dynamic declaration did not reserve the listener")
	}
	in.Facts.Observation.Mappings = nil
	r.Reason, r.Service, r.Choices = "ServiceUnknown", nil, nil
	in.Requests[1] = r
	if in.Plans()[0].Reason != "Unknown" {
		t.Fatal("unknown Service with same logical listener did not block")
	}
	r.App.Spec.Mappings[0].ExternalPorts = portList("9443")
	r.App.Spec.Mappings[0].IPs = []api.Name{"192.0.2.2"}
	if in.Plans()[0].Action != Add {
		t.Fatal("disjoint unknown Service blocked an unrelated listener")
	}
}

func TestDynamicPortSharing(t *testing.T) {
	in := dynamicInput(fixture())
	r := fixture()
	r.App.UID, r.Gateway = "b", in.Gateway
	r.App.Spec.Mappings[0].ExternalPorts = portList("9443")
	r.Resolve()
	in.Requests = append(in.Requests, r)
	in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
	for _, kind := range []string{"Addresses", "Ports", "Combined"} {
		in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = []string{kind}
		for _, p := range in.Plans() {
			if (p.Action == Add) != (kind != "Addresses") {
				t.Fatal("incorrect logical multi-port profile", kind, p.Reason)
			}
		}
		slices.Reverse(in.Requests)
	}
	r.Service.UID = "other"
	r.Resolve()
	in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
	in.Requests[0] = r
	for _, p := range in.Plans() {
		if p.Reason != "Conflict" {
			t.Fatal("shared target across Service ownership")
		}
	}
}
