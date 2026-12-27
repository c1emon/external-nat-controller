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

func TestClaimEndpointAndRequestGeneration(t *testing.T) {
	_, _, v := existingMapping()
	v.Mapping.TargetAddress = "192.0.2.10"
	v.Mapping.TargetPort = 443
	v.Mapping.Protocol = "TCP"
	v.Mapping.ExternalPort = 8443
	const name = "ext-nat-631b71ced4ed8c9c028f48a8467be54f6abaad2f44da2755a7770c6e"
	if endpointName(v.Candidate) != name {
		t.Fatal("expected digest of 192.0.2.10/TCP/443")
	}
	v.ReservationUID = "original"
	v.RequestID = "A"
	v.Intent = "Reserve"
	v.RequestGeneration = 1
	v.ReservationGeneration = 1
	x := &VIPReservationClaim{Spec: v.claimSpec()}
	x.Name, x.UID, x.Generation, x.Finalizers = name, "original", 1, []string{finalizer}
	x.Status = VIPReservationClaimStatus{RequestID: "A", ObservedGeneration: 1, Result: "Reserved"}
	if !v.matchesClaim(x) || !claimConfirmed(x, "Reserved") {
		t.Fatal("original receipt")
	}
	for _, finalizers := range [][]string{nil, {"other"}, {finalizer, "other"}} {
		copy := x.DeepCopy()
		copy.Finalizers = finalizers
		if v.matchesClaim(copy) {
			t.Fatal("accepted an unexpected finalizer set")
		}
	}
	// Reusing ID A after B cannot transfer A's old receipt to generation 3.
	x.Generation = 3
	if v.matchesClaim(x) || claimConfirmed(x, "Reserved") {
		t.Fatal("old A receipt matched new A")
	}
	current := *v
	current.RequestGeneration, current.ReservationGeneration = 3, 3
	if !current.matchesClaim(x) || sameReservationIdentity(v, &current) {
		t.Fatal("unrelated request generations merged")
	}
	x.Status.ObservedGeneration = 3
	if !claimConfirmed(x, "Reserved") {
		t.Fatal("current A rejected")
	}
}
