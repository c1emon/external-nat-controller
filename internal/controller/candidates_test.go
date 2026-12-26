package controller

import (
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func candidates() []mapping.Request {
	var c mapping.Choice
	for _, vip := range []string{"192.0.2.1", "192.0.2.2"} {
		m, _ := mapping.Identify(mapping.Owner{MappingUID: "x", GatewayUID: "g", ServiceUID: "s", GroupID: "1"}, g.Mapping{TargetAddress: vip, TargetPort: 443, ExternalPort: 8443, Interface: "wan", Protocol: "TCP", AddressType: "Static", Family: "IPv4", Mode: "DNAT", ExternalAddress: "203.0.113.10"})
		c.Options = append(c.Options, mapping.Candidate{Mapping: m, Reservation: "Cooperative"})
	}
	return []mapping.Request{{Choices: []mapping.Choice{c}}}
}
