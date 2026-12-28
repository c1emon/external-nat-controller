package mapping

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
)

func TestCheckAddressRequirements(t *testing.T) {
	static := gateway.Mapping{Mode: "DNAT", AddressType: "Static", Family: "IPv6", Interface: "wan", ExternalAddress: "fd40::2"}
	dynamic := static
	dynamic.AddressType, dynamic.ExternalAddress = "Dynamic", ""
	direct := static
	direct.Mode, direct.AddressType = "Firewall", "Direct"
	direct.ExternalAddress, direct.TargetAddress = "2001:db8::1", "2001:db8::1"
	q, _ := InterfaceQuery(static)
	if _, needed := InterfaceQuery(direct); needed {
		t.Fatal("Direct depends on WAN ownership of a Service VIP")
	}
	f := Facts{Revision: "10", Interfaces: map[gateway.Query]gateway.Snapshot{}}
	for _, state := range []string{"Unknown", "NotReady"} {
		f.Interfaces[q] = gateway.Snapshot{Query: q, State: state}
		if checks, known := f.CheckCandidates([]gateway.Mapping{static, dynamic, direct}); !known || len(checks) != 2 || checks[0] != dynamic || checks[1] != direct {
			t.Fatal("wrong logical checks", state)
		}
	}
	f.Interfaces[q] = gateway.Snapshot{Query: q, State: "Ready", Addresses: []gateway.Address{{Address: "FD40:0::2", State: "Available"}}}
	if f.CheckBlock(static) != "" {
		t.Fatal("canonical IPv6 address rejected")
	}
	other := static
	other.Interface = "another"
	if f.CheckBlock(other) != "Unknown" {
		t.Fatal("address reused across interfaces")
	}
	f.InvalidatedRead = true
	if checks, _ := f.CheckCandidates([]gateway.Mapping{static, dynamic, direct}); len(checks) != 0 {
		t.Fatal("invalidated interface view used for checks")
	}
}

func TestWaitingStaticRetainsConflictAndOwnership(t *testing.T) {
	in := competition()
	// The other entry has a different approved address but shares this VIP.
	g := in.Gateway
	name := api.GroupName("second")
	g.Spec.ExternalIPGroups[0].Default = true
	g.Spec.ExternalIPGroups = append(g.Spec.ExternalIPGroups, api.ExternalIPGroup{Name: name, Family: "IPv4", Addresses: []api.Name{"203.0.113.11"}})
	g.Status.ExternalIPGroups = append(g.Status.ExternalIPGroups, api.GroupIdentity{Name: name, GroupID: "2"})
	in.Requests[1].App.Spec.Mappings[0].ExternalIPGroupRefs = &api.GroupRefs{IPv4: &name}
	for i := range in.Requests {
		in.Requests[i].Gateway = g
		in.Requests[i].Resolve()
	}
	c := in.Requests[0].Choices[0].Options[0]
	id := c.Mapping.MappingID
	q, _ := InterfaceQuery(c.Mapping)
	in.Facts.Decisions = map[string]string{in.Requests[1].Choices[0].Options[0].Mapping.MappingID: "Allow"}
	in.Facts.Interfaces = map[gateway.Query]gateway.Snapshot{q: {Query: q, State: "Ready", Addresses: []gateway.Address{{Address: "203.0.113.11", State: "Available"}}}}
	p := in.Plans()
	if p[0].Reason != "StaticAddressUnavailable" || p[1].Reason != "Unknown" || p[1].Action == Add {
		t.Fatal("missing address let another contender win", p[0].Reason, p[1].Reason)
	}
	in.Old = []Prior{prior(c)}
	p = in.Plans()
	if p[0].Action != Keep || p[1].Mapping.MappingID != id || p[1].Selected || p[1].Reason != "StaticAddressUnavailable" || p[2].Reason != "Conflict" {
		t.Fatal("waiting entry lost ownership", p[0].Action, p[1].Reason, p[2].Reason)
	}
}
