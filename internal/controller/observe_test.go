package controller

import (
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"testing"
	"time"
)

func TestPartialNegative(t *testing.T) {
	owner := mapping.Owner{MappingUID: "one", GatewayUID: "gateway", ServiceUID: "web", GroupID: "group"}
	m, err := mapping.Identify(owner, gateway.Mapping{Interface: "wan", Mode: "DNAT", Family: "IPv4", AddressType: "Static", ExternalAddress: "192.0.2.1", TargetAddress: "10.0.0.2", Protocol: "TCP", TargetPort: 443, ExternalPort: 8443})
	if err != nil {
		t.Fatal(err)
	}
	v := responsibility{Candidate: mapping.Candidate{Owner: owner, Mapping: m}, Base: "1", Rejection: "Rejected", RetryAfter: time.Unix(80, 0)}
	now := time.Unix(100, 0)
	rev := "4"
	off := false
	ep := gateway.Endpoint{Address: m.ExternalAddress, Category: "GlobalUnicast", EndpointVersion: "3", Commit: gateway.Commit{Result: "Succeeded", AppliedAt: &now}, Runtime: gateway.Runtime{Result: "Match", CheckedAt: &now}}
	o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true}, Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off}, Mappings: []gateway.Declaration{{Mapping: m, BaseRevision: "1", MappingVersion: "2", Phase: "Active", Endpoints: []gateway.Endpoint{ep}}}}
	v.inspect(o, true)
	if v.Rejection != "" || !v.RetryAfter.IsZero() || v.Version != "2" || len(v.History) != 1 || v.History[0].Commit != mapping.Yes {
		t.Fatal("acceptance")
	}
	o.Coverage.Declarations = false
	entry := &o.Mappings[0].Endpoints[0]
	entry.Runtime.Result = "Mismatch"
	v.inspect(o, false)
	if v.History[0].InvalidatedAt.IsZero() {
		t.Fatal("partial mismatch")
	}
	o.Coverage.Declarations = true
	entry.Runtime.Result = "Match"
	v.inspect(o, true)
	if v.History[len(v.History)-1].Commit != mapping.No {
		t.Fatal("equal match")
	}
	later := now.Add(time.Second)
	entry.Runtime.CheckedAt = &later
	v.inspect(o, true)
	if v.History[0].Commit != mapping.Yes || !v.History[0].CheckedAt.Equal(later) || !v.History[0].AppliedAt.Equal(now) {
		t.Fatal("later match")
	}
	entry.EndpointVersion = "4"
	entry.Runtime.Result = "Missing"
	v.inspect(o, false)
	if v.EndpointVersion != "4" || v.History[len(v.History)-1].Commit != mapping.No {
		t.Fatal("old version")
	}
	entry.EndpointVersion = "3"
	entry.Runtime.Result = "Match"
	v.inspect(o, true)
	if v.EndpointVersion != "4" || len(v.History) != 2 || v.History[1].InvalidatedAt.IsZero() {
		t.Fatal("late success replaced newer failure")
	}
}

func TestRiskRequiresCurrentCompleteView(t *testing.T) {
	rev := "4"
	off := false
	complete := gateway.Observation{
		Header:     gateway.Header{APIVersion: "v1", Revision: &rev},
		Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off},
	}
	f := mapping.Facts{Revision: rev, Observation: complete}
	v := responsibility{RiskUnknown: true, Op: &operation{Expected: "3", Revision: "5"}}
	v.checkRisk(f, true)
	if !v.risky() {
		t.Fatal("older observation cleared risk")
	}
	v.Op.Revision = "4"
	v.checkRisk(f, false)
	if !v.risky() {
		t.Fatal("stale dependencies cleared risk")
	}
	f.Observation.Coverage.Runtime = false
	v.checkRisk(f, true)
	if !v.risky() {
		t.Fatal("partial view cleared risk")
	}
	f.Observation = complete
	v.checkRisk(f, true)
	if v.risky() {
		t.Fatal("complete current view could not clear risk")
	}
	f.Additional = &gateway.Observation{Risks: []gateway.Risk{{Scope: "Gateway"}}}
	v.checkRisk(f, true)
	if !v.risky() {
		t.Fatal("ignored risk from the other read")
	}
}
