package controller

import (
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestDeviceRetirementEvidence(t *testing.T) {
	yes, no := true, false
	zero, one := uint64(0), uint64(1)
	rev, other := "10", "11"
	protection := gateway.Protection{Complete: true, Retiring: &yes, EmergencyDisabled: &no}
	header := gateway.Header{Revision: &rev}
	facts := mapping.Facts{
		Revision:    rev,
		Status:      gateway.Status{Header: header, Protection: protection, Usage: gateway.Usage{Mappings: &zero, Endpoints: &zero}},
		Observation: gateway.Observation{Header: header, Protection: protection, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true}},
	}
	if !deviceRetirementEvidence(facts) {
		t.Fatal("rejected complete local retirement evidence")
	}
	for name, change := range map[string]func(*mapping.Facts){
		"status alone":      func(f *mapping.Facts) { f.Observation.Protection.Retiring = &no },
		"observation alone": func(f *mapping.Facts) { f.Status.Protection.Retiring = nil },
		"changed revision":  func(f *mapping.Facts) { f.Observation.Revision = &other },
		"partial status":    func(f *mapping.Facts) { f.Status.Protection.Complete = false },
		"incident":          func(f *mapping.Facts) { f.Observation.Protection.Incidents = []gateway.Incident{{EventID: "event"}} },
		"unknown usage":     func(f *mapping.Facts) { f.Status.Usage.Mappings = nil },
		"endpoint":          func(f *mapping.Facts) { f.Status.Usage.Endpoints = &one },
		"declaration":       func(f *mapping.Facts) { f.Observation.Mappings = []gateway.Declaration{{}} },
		"risk":              func(f *mapping.Facts) { f.Observation.Risks = []gateway.Risk{{Scope: "Gateway"}} },
		"invalidated":       func(f *mapping.Facts) { f.InvalidatedRead = true },
	} {
		f := facts
		change(&f)
		if deviceRetirementEvidence(f) {
			t.Error("accepted", name)
		}
	}
}
