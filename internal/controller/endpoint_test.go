package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"testing"
)

func TestCrossGatewayProtection(t *testing.T) {
	c, _, v := existingMapping()
	candidate := v.Candidate
	candidate.Owner.MappingUID = "b"
	candidate.Owner.GatewayUID = "peer"
	candidate.Mapping.MappingID = "other"
	if _, ok := c.db.share(candidate); !ok {
		t.Fatal("same service")
	}
	candidate.Reservation = "Cooperative"
	if _, ok := c.db.share(candidate); ok {
		t.Fatal("independent to cooperative")
	}
	candidate.Reservation = "Independent"
	candidate.Owner.ServiceUID = "new"
	if _, ok := c.db.share(candidate); ok {
		t.Fatal("different UID")
	}
	candidate.Mapping.TargetPort++
	if _, ok := c.db.share(candidate); !ok {
		t.Fatal("unrelated endpoint")
	}
	m := candidate.Mapping
	d := gateway.Deviation{TargetAddress: &m.TargetAddress, Protocol: &m.Protocol, TargetPort: &m.TargetPort, Withdrawal: "Pending"}
	v.Deviations = []gateway.Deviation{d}
	if _, ok := c.db.share(candidate); ok {
		t.Fatal("misdirected")
	}
	o := gateway.Observation{Risks: []gateway.Risk{{Scope: "Gateway", Deviations: []gateway.Deviation{d}}}}
	g := new(api.NATGateway)
	trackUnsafe(g, mapping.Facts{Observation: o})
	trackUnsafe(g, mapping.Facts{})
	if len(g.Status.UnsafeEndpoints) != 1 || g.Status.UnsafeEndpoints[0] != endpointName(candidate) {
		t.Fatal("lost orphan risk")
	}
}
