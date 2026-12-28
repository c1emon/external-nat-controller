package controller

import (
	"context"
	"testing"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/api/meta"
)

type healthReader struct {
	*familyReader
	status g.Status
	view   g.Observation
}

func (r healthReader) Status(context.Context) (g.Status, error)       { return r.status, nil }
func (r healthReader) Observe(context.Context) (g.Observation, error) { return r.view, nil }

func TestGatewayHealth(t *testing.T) {
	c, req, v := existingMapping()
	req.Policy.VIP.Default = "Cooperative"
	req.Resolve()
	c.input.Requests[0] = req
	v.Candidate, v.ReservationUID = req.Choices[0].Options[0], "bound"
	gw := req.Gateway
	identity(gw)
	gw.Status.ConfirmedBy = "confirmed"
	gw.Finalizers = []string{finalizer}
	rev := "10"
	base := &familyReader{
		Header:     g.Header{APIVersion: "v1", Revision: &rev},
		Protection: g.Protection{Complete: true, EmergencyDisabled: new(bool), Retiring: new(bool)},
		profiles:   []g.Profile{{Family: "IPv4", Protocol: "TCP", AddressType: "Static", Mode: "DNAT"}},
		calls:      map[string]int{},
	}
	for _, tc := range []struct {
		health, reason string
		alter          func(*healthReader)
	}{
		{"Unknown", "GatewayHealthUnknown", nil},
		{"Degraded", "GatewayHealthDegraded", nil},
		{"Unknown", "ProtectionUnknown", func(r *healthReader) { r.status.Protection.Complete = false }},
		{"Degraded", "ProtectionUnknown", func(r *healthReader) { r.view.Protection.Complete = false }},
		{"Ready", "ProtectionUnknown", func(r *healthReader) { r.view.Coverage.Runtime = false }},
		{"Ready", "ProtectionUnknown", func(r *healthReader) { r.view.Risks = []g.Risk{{Scope: "Gateway"}} }},
		{"Degraded", "ProtectionUnknown", func(r *healthReader) { r.view.Risks = []g.Risk{{Scope: "Gateway"}} }},
		{"Ready", "", nil},
	} {
		status, _ := base.Status(t.Context())
		view, _ := base.Observe(t.Context())
		status.Health = tc.health
		reader := healthReader{base, status, view}
		if tc.alter != nil {
			tc.alter(&reader)
		}
		f := probe(t.Context(), reader, c.input.Requests)
		management(gw, f)
		ready := meta.FindStatusCondition(gw.Status.Conditions, "Ready")
		if f.Reason != tc.reason || f.Revision != rev || f.InvalidatedRead || f.Failed || gw.Status.Reason != tc.reason ||
			!meta.IsStatusConditionTrue(gw.Status.Conditions, "Connected") || ready == nil {
			t.Fatalf("%s: want %q, got %q", tc.health, tc.reason, f.Reason)
		}
		gw.Status.PendingRound = "round"
		if writable(gw, f, true) != (tc.reason == "") || writable(gw, f, false) != (tc.alter == nil) {
			t.Fatalf("%s: incorrect create/restore or cleanup gate", tc.reason)
		}
		gw.Status.PendingRound = ""
		if tc.reason == "" {
			if ready.Status != "True" || base.calls["enumerate"] != 1 {
				t.Fatal("health recovery did not resume discovery")
			}
			continue
		}
		if ready.Status != "Unknown" || ready.Reason != tc.reason || len(f.Decisions) != 0 || base.calls["enumerate"] != 0 {
			t.Fatalf("unsafe admission for %s", tc.reason)
		}
		in := mapping.Input{Gateway: gw, Current: true, Requests: c.input.Requests, Facts: f}
		plans := in.Plans()
		s := mapping.Public(req, plans)
		if len(plans) != 1 || plans[0].Action != mapping.Wait || len(s.Decisions) != 1 ||
			s.Decisions[0].Reason != tc.reason || assess(&s).State != "Degraded" {
			t.Fatalf("new mapping lost %s", tc.reason)
		}
		unsupported := in
		unsupported.Facts.Capabilities.Profiles = nil
		if got := unsupported.Plans()[0].Reason; got != "UnsupportedProfile" {
			t.Fatalf("gateway state hid a known profile mismatch: %s", got)
		}
		if tc.alter != nil {
			continue
		}
		// A bound Claim and a known declaration do not authorize expansion.
		in.Old = c.db.Prior(gw.Name)
		in.Facts.Observation.Mappings = []g.Declaration{{Mapping: v.Mapping, MappingVersion: v.Version, BaseRevision: v.Base, Phase: "Active"}}
		lookup := func(*mapping.Plan, *responsibility) reservationStatus { return reservationStatus{observed: true} }
		s = projectStatus(mapping.IndexRequest(req, in.Plans()), c.db, in.Facts, true, lookup)
		if len(s.Decisions) != 1 || s.Decisions[0].ClaimState != "Reserved" || s.Decisions[0].Eligible != "Unknown" ||
			s.Decisions[0].Reason != tc.reason || len(s.Mappings) != 1 || s.Mappings[0].Reason != tc.reason ||
			s.Mappings[0].ConfigSynced != "True" || assess(&s).State != "Degraded" {
			t.Fatalf("bound mapping lost health or reservation evidence for %s: decisions=%d mappings=%d state=%s", tc.reason, len(s.Decisions), len(s.Mappings), assess(&s).State)
		}
		withdrawn := *v
		withdrawn.Withdrawn = true
		if withdrawn.clearForHandoff(in.Facts.Observation) {
			t.Fatal("live declaration permitted Claim handoff")
		}
	}
}
