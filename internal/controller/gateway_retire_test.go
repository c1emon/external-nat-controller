package controller

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestDeviceRetirementSticky(t *testing.T) {
	retiring := gateway.Protection{Retiring: new(true)}
	active := gateway.Protection{Complete: true, Retiring: new(false), EmergencyDisabled: new(false)}
	for _, f := range []mapping.Facts{
		{Status: gateway.Status{Protection: retiring}},
		{Observation: gateway.Observation{Protection: retiring}},
		{InvalidatedRead: true, Additional: &gateway.Observation{Protection: retiring}},
	} {
		g := new(api.NATGateway)
		captureIncidents(g, f)
		management(g, mapping.Facts{Status: gateway.Status{Protection: active}, Observation: gateway.Observation{Protection: active}})
		if !g.Status.DeviceRetiring || !locked(g.Status) {
			t.Fatal("retirement lock lost on subsequent active read")
		}
	}
}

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
	retained := func() responsibility {
		return responsibility{Cleaning: true, RiskUnknown: true, Version: "8", EndpointVersion: rev,
			Op: &operation{Kind: "Delete", Expected: "9", Revision: rev}, CreateOp: &operation{Kind: "Create", Expected: "7", Revision: "8"}}
	}
	v := retained()
	v.checkRisk(facts, false)
	if !v.RiskUnknown {
		t.Fatal("stale dependencies cleared risk")
	}
	v.checkRisk(facts, true)
	if v.risky() || v.Withdrawn {
		t.Fatal("retirement should resolve read uncertainty without authorizing withdrawal")
	}
	for name, change := range map[string]func(*responsibility){
		"still wanted":         func(v *responsibility) { v.Cleaning = false },
		"newer endpoint":       func(v *responsibility) { v.EndpointVersion = other },
		"newer mapping":        func(v *responsibility) { v.Version = other },
		"pending delete":       func(v *responsibility) { v.Op.Pending = true },
		"pending create":       func(v *responsibility) { v.CreateOp.Pending = true },
		"unfenced CAS":         func(v *responsibility) { v.Op.Expected = rev },
		"newer receipt":        func(v *responsibility) { v.Op.Revision = other },
		"newer create receipt": func(v *responsibility) { v.CreateOp.Revision = other },
	} {
		v := retained()
		change(&v)
		v.checkRisk(facts, true)
		if !v.RiskUnknown {
			t.Error("cleared uncertainty with", name)
		}
	}
	v = retained()
	v.Unscoped = true
	v.checkRisk(facts, true)
	if !v.Unscoped {
		t.Fatal("lost retained device risk")
	}
	for name, change := range map[string]func(*mapping.Facts){
		"status alone":      func(f *mapping.Facts) { f.Observation.Protection.Retiring = &no },
		"observation alone": func(f *mapping.Facts) { f.Status.Protection.Retiring = nil },
		"changed revision":  func(f *mapping.Facts) { f.Observation.Revision = &other },
		"partial status":    func(f *mapping.Facts) { f.Status.Protection.Complete = false },
		"partial coverage":  func(f *mapping.Facts) { f.Observation.Coverage.Runtime = false },
		"failed":            func(f *mapping.Facts) { f.Failed = true },
		"additional":        func(f *mapping.Facts) { f.Additional = &gateway.Observation{} },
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
		v := retained()
		v.checkRisk(f, true)
		if !v.RiskUnknown {
			t.Error("cleared risk with", name)
		}
	}
}
