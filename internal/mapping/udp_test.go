package mapping

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func mixedRequest() Request {
	r := fixture()
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"TCP", "UDP"}
	port := intstr.FromInt(443)
	r.App.Spec.Mappings[0].ServicePorts = &port
	r.Service.Spec.Ports = append(r.Service.Spec.Ports, core.ServicePort{Port: 443, Protocol: "UDP"})
	r.Resolve()
	return r
}

func TestProtocolSelection(t *testing.T) {
	r := mixedRequest()
	if len(r.Choices) != 2 {
		t.Fatal("default protocols")
	}
	tcp, udp := r.Choices[0].Options[0], r.Choices[1].Options[0]
	if tcp.Mapping.Protocol != "TCP" || udp.Mapping.Protocol != "UDP" || tcp.Mapping.MappingID == udp.Mapping.MappingID ||
		collision(tcp.Mapping, udp.Mapping) || !collision(udp.Mapping, udp.Mapping) {
		t.Fatal("same-number identities")
	}
	err := "unavailable"
	r.Service.Status.LoadBalancer.Ingress[0].Ports = []core.PortStatus{{Port: 443, Protocol: "UDP", Error: &err}}
	r.Resolve()
	in := Input{Gateway: r.Gateway}
	if r.Choices[0].Options[0].PortError || !r.Choices[1].Options[0].PortError || in.Invalid(r, prior(udp)) {
		t.Fatal("UDP port error affects another protocol or revokes the existing mapping")
	}
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"TCP"}
	r.Resolve()
	if r.Choices[1].Reason != "Denied" || r.Choices[1].Protocol != "" || !in.Invalid(r, prior(udp)) || in.Invalid(r, prior(tcp)) {
		t.Fatal("implicit denied protocol was disclosed or not revoked independently")
	}
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"*"}
	r.App.Spec.Mappings[0].Protocols = []api.Protocol{"UDP", "TCP"}
	r.Service.Spec.Ports = r.Service.Spec.Ports[:1]
	r.Resolve()
	if r.Choices[0].Reason != "MissingPort" || r.Choices[0].Protocol != "UDP" || !in.Invalid(r, prior(udp)) || in.Invalid(r, prior(tcp)) {
		t.Fatal("Service UDP removal")
	}
	r.Service = nil
	r.Reason = "ServiceUnknown"
	r.Resolve()
	if in.Invalid(r, prior(udp)) {
		t.Fatal("Service read error revoked UDP")
	}
}

func TestProtocolArbitration(t *testing.T) {
	r := mixedRequest()
	r.Gateway.Status.ConfirmedBy, r.Gateway.Status.GatewayUID = "ok", "g"
	tcp, udp := r.Choices[0].Options[0], r.Choices[1].Options[0]
	in := Input{Current: true, Gateway: r.Gateway, Facts: Facts{Revision: "10", Decisions: map[string]string{tcp.Mapping.MappingID: "Allow", udp.Mapping.MappingID: "Allow"}}}
	r.App.Spec.Mappings[0].Protocols = []api.Protocol{"UDP"}
	r.Resolve()
	in.Requests = []Request{r}
	in.Old = []Prior{prior(tcp)}
	if plans := in.Plans(); plans[0].Action != Cleanup || plans[1].Action != Add {
		t.Fatal("TCP cleanup claimed UDP slot")
	}
	in.Requests[0].Reason = "ServiceUnknown"
	if in.uncertainConflict(tcp) || !in.uncertainConflict(udp) {
		t.Fatal("unreadable Service must only block the requested protocol")
	}
	other := udp
	other.Mapping.ExternalPort++
	cap := gateway.Capabilities{Profiles: []gateway.Profile{{Family: "IPv4", Mode: "DNAT", AddressType: "Static", Protocol: "TCP", MultipleExternalEntries: []string{"Ports"}}}}
	if shareSupported(udp, other, cap) {
		t.Fatal("UDP borrowed TCP sharing support")
	}
	cap.Profiles[0].Protocol = "UDP"
	if !shareSupported(udp, other, cap) {
		t.Fatal("missing UDP sharing support")
	}
}

func TestProfileChangeKeepsOwnership(t *testing.T) {
	r := mixedRequest()
	tcp, udp := r.Choices[0].Options[0], r.Choices[1].Options[0]
	f := Facts{Revision: "10", Capabilities: gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{
		{Family: "IPv4", Mode: "DNAT", Protocol: "TCP", AddressType: "Static"},
		{Family: "IPv4", Mode: "DNAT", Protocol: "UDP", AddressType: "Dynamic"},
	}}}
	in := Input{Current: true, Gateway: r.Gateway, Requests: []Request{r}, Old: []Prior{prior(tcp), prior(udp)}, Facts: f}
	if plans := in.Plans(); plans[1].Action != Keep || plans[3].Reason != "UnsupportedProfile" || plans[3].Selected {
		t.Fatal("profile loss revoked ownership or combined unrelated capabilities")
	}
	r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP"}
	r.Resolve()
	in.Requests[0] = r
	if plans := in.Plans(); plans[0].Action != Keep || plans[1].Action != Cleanup {
		t.Fatal("missing profile prevented explicit withdrawal")
	}
}
