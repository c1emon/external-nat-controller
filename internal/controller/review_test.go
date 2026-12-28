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
func TestIneligibleRuntimeFacts(t *testing.T) {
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
	for _, reason := range []string{"LocalDenied", "UnsupportedProfile"} {
		f := mapping.Facts{Revision: rev, Observation: o}
		if reason == "LocalDenied" {
			f.Decisions = map[string]string{m.MappingID: "Deny"}
		} else {
			f.Capabilities = gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{
				{Family: "IPv4", Mode: "DNAT", AddressType: "Static", Protocol: "UDP"},
			}}
		}
		c.input.Facts = f
		c.input.Old = c.db.Prior("edge")
		plans := c.input.Plans()
		if plans[0].Action != mapping.Keep || plans[1].Action != mapping.Wait || plans[1].Selected || eligible(mapping.IndexRequest(r, plans), v, f, true) {
			t.Fatal(reason, "unexpected selection or loss of ownership")
		}
		s := c.results(t.Context(), r, plans, c.db, f, true)
		if len(s.Mappings) != 1 || s.Mappings[0].MappingID != m.MappingID || s.Mappings[0].MappingVersion != v.Version ||
			s.Mappings[0].Reason != reason || len(s.Mappings[0].Endpoints) != 1 {
			t.Fatal(reason, "lost owned entry or diagnosis", s.Decisions)
		}
		ep := s.Mappings[0].Endpoints[0]
		if ep.Eligible != "False" || ep.RuntimeVerified != "True" || ep.LastCheckedAt != stamp(now) {
			t.Fatal(reason, "lost runtime or refreshed time")
		}
	}
	o.Mappings = nil
	v.inspect(o, false)
	v.inspect(gateway.Observation{}, false)
	if v.History[0].Commit != mapping.No {
		t.Fatal("resurrected after loss")
	}
}

func TestUnsupportedProfileDisclosure(t *testing.T) {
	c, r, v := existingMapping()
	c.input.Facts = mapping.Facts{Revision: "3", Capabilities: gateway.Capabilities{Compatibility: "Full"}}
	status := func() api.NATMappingStatus {
		r.Resolve()
		c.input.Requests[0] = r
		return c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
	}
	v.Phase = "Paused"
	dup := r.App.Spec.Mappings[0]
	dup.Name = "copy"
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, dup)
	if s := status(); len(s.Mappings) != 1 || s.Mappings[0].Reason != "UnsupportedProfile" ||
		len(s.Decisions) != 2 || s.Decisions[1].Reason != "Duplicate" {
		t.Fatal("duplicate or lost diagnosis", s.Decisions)
	}
	r.App.Spec.Mappings = r.App.Spec.Mappings[:1]
	r.App.Spec.Mappings[0].IPs = nil
	if s := status(); len(r.Choices[0].Options) != 2 || len(s.Mappings) != 0 {
		t.Fatal("ambiguous choice disclosed a prior VIP")
	}
	r.App.Spec.Mappings[0].IPs = dup.IPs
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"UDP"}
	if s := status(); len(s.Mappings) != 0 || len(s.Decisions) != 1 || s.Decisions[0].Reason != "Denied" {
		t.Fatal("profile status exposed a revoked target", s.Decisions)
	}
}
