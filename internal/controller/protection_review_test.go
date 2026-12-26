package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"testing"
)

func TestPendingClosureRisk(t *testing.T) {
	e := &Engine{writer: &writer{term: "new"}}
	s := api.NATGatewayStatus{PendingRound: "lost", RoundTerm: "new"}
	m := candidates()[0].Choices[0].Options[0]
	d := gateway.Deviation{TargetAddress: &m.Mapping.TargetAddress, TargetPort: &m.Mapping.TargetPort, Protocol: &m.Mapping.Protocol, Withdrawal: "Pending"}
	f := &mapping.Facts{Observation: gateway.Observation{Risks: []gateway.Risk{{Deviations: []gateway.Deviation{d}}}}}
	e.closing.Store(s.PendingRound, closure{observed: f})
	if !e.unresolvedEndpoint(s, endpointName(m)) || e.unresolvedEndpoint(s, "other") {
		t.Fatal("closure scope")
	}
	s.RoundTerm = "old"
	if !e.unresolvedEndpoint(s, "other") {
		t.Fatal("lost scope across term")
	}
}
func TestCleanupReviewRevocation(t *testing.T) {
	c, q, v := existingMapping()
	c.batch.Gateway = q.Gateway
	v.Cleaning = true
	v.Op = &operation{Kind: "Create"}
	v.Review = &cleanupReview{EntryID: v.entryID(), IncidentID: "old"}
	q.App.Status = api.NATMappingStatus{}
	c.publicReviews(&q.App.Status, q)
	if len(q.App.Status.CleanupReviews) != 1 {
		t.Fatal("setup")
	}
	q.Gateway.Spec.Policies = nil
	c.invalidate(t.Context())
	if len(q.App.Status.CleanupReviews) > 0 {
		t.Fatal("leaked review after policy change")
	}
}
func TestCleanupFences(t *testing.T) {
	v := responsibility{Review: &cleanupReview{IncidentID: "old"}, Op: &operation{Kind: "Delete", Expected: "8", Revision: "9"}}
	rev := "5"
	var o gateway.Observation
	o.Revision = &rev
	if v.pastWrites(o) {
		t.Fatal("earlier than delete")
	}
	rev = "9"
	if !v.pastWrites(o) {
		t.Fatal("lost fence")
	}
	v.checkRisk(mapping.Facts{InvalidatedRead: true}, false)
	if v.Review != nil {
		t.Fatal("stale review")
	}
	v.mergeRisks(make([]gateway.Risk, 1025))
	if !affectsEndpoint(&v, "unrelated") {
		t.Fatal("overflow not fenced")
	}
}
func TestUnusedModeSwitch(t *testing.T) {
	_, _, v := existingMapping()
	s := Snapshot{Policy: mapping.ParsePolicy("defaultFamilies: [IPv4]\nvipReservation: {default: Cooperative}"), Current: true}
	if v.unusedIndependent(s) {
		t.Fatal("live switch")
	}
	v.Base = ""
	v.Version = ""
	if !v.unusedIndependent(s) {
		t.Fatal("unused preparation")
	}
}
