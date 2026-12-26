package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"testing"
	"time"
)

func TestViolationEvidence(t *testing.T) {
	g := new(api.NATGateway)
	d := gateway.Declaration{Reasons: []string{"PortViolation"}, MappingVersion: "2"}
	f := mapping.Facts{Observation: gateway.Observation{Mappings: []gateway.Declaration{d}}}
	captureIncidents(g, f)
	if !g.Status.Paused || len(g.Status.Incidents) != 1 {
		t.Fatal("unreported violation")
	}
	g.Status = api.NATGatewayStatus{Acknowledged: violationKeys(f)}
	captureIncidents(g, f)
	if g.Status.Paused {
		t.Fatal("same evidence")
	}
	f.Observation.Mappings[0].MappingVersion = "4"
	captureIncidents(g, f)
	if !g.Status.Paused {
		t.Fatal("new evidence")
	}
}
func TestNewViolationDuringResume(t *testing.T) {
	g := new(api.NATGateway)
	d := gateway.Declaration{Reasons: []string{"PortViolation"}, MappingVersion: "2"}
	f := mapping.Facts{Observation: gateway.Observation{Mappings: []gateway.Declaration{d}}}
	captureIncidents(g, f)
	g.Status.Incidents[0].ActionUID = "pending"
	f.Observation.Mappings[0].MappingVersion = "4"
	captureIncidents(g, f)
	if len(g.Status.Incidents) != 2 || g.Status.Incidents[1].ActionUID != "" || g.Status.Incidents[0].Evidence[0] == g.Status.Incidents[1].Evidence[0] {
		t.Fatal("expanded confirmation")
	}
}
func TestRejectedRestoreAtomic(t *testing.T) {
	v := responsibility{Op: &operation{Kind: "Restore", Pending: true}}
	v.recordReceipt(gateway.Receipt{Results: []gateway.Result{{Outcome: "Rejected"}}}, nil, time.Now())
	if v.Op.Pending || v.Op.RetryAfter.IsZero() {
		t.Fatal("stuck after rejection")
	}
}
func TestLocalDenialFacts(t *testing.T) {
	c, r, v := existingMapping()
	m := v.Mapping
	now := time.Now()
	rev := "3"
	off := false
	o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true}, Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off}, Mappings: []gateway.Declaration{{Mapping: m, BaseRevision: "1", MappingVersion: "2", Phase: "Active", Endpoints: []gateway.Endpoint{{Address: m.ExternalAddress, Category: "GlobalUnicast", EndpointVersion: "3", Commit: gateway.Commit{Result: "Succeeded", AppliedAt: &now}, Runtime: gateway.Runtime{Result: "Match", CheckedAt: &now}}}}}}
	v.inspect(o, true)
	later := now.Add(time.Second)
	o.Mappings[0].Endpoints[0].Runtime.CheckedAt = &later
	v.inspect(o, false)
	c.input.Facts = mapping.Facts{Revision: rev, Observation: o, Decisions: map[string]string{m.MappingID: "Deny"}}
	s := c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
	if len(s.Mappings) != 1 || len(s.Mappings[0].Endpoints) != 1 {
		t.Fatal("lost owned entry")
	}
	ep := s.Mappings[0].Endpoints[0]
	if ep.Eligible != "False" || ep.RuntimeVerified != "True" || ep.LastCheckedAt != stamp(now) {
		t.Fatal("lost runtime or refreshed time")
	}
	o.Mappings = nil
	v.inspect(o, false)
	v.inspect(gateway.Observation{}, false)
	if v.History[0].Commit != mapping.No {
		t.Fatal("resurrected after loss")
	}
}
