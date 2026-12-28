package controller

import (
	"fmt"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestDynamicOverflowWithoutNegativeTime(t *testing.T) {
	_, q, r := firewallCycle(t)
	v, o := dynamicObservation(t)
	r.Format = 3
	r.Entries[v.Mapping.MappingID] = v
	v.inspect(o, true)
	save := func() {
		t.Helper()
		var err error
		r.secret.Data, err = encode(r.journal)
		if err != nil {
			t.Fatal(err)
		}
	}
	save()
	d := &o.Mappings[0]
	d.Reasons = nil
	for i := 1; i <= 5000; i++ {
		d.Endpoints = append(d.Endpoints, dynamicAttempt(fmt.Sprintf("2001:db8::%x", i), "15", 15))
	}
	v.inspect(o, true)
	if err := r.reserveCleanup(); err != nil {
		t.Fatal(err)
	}
	save()
	restored, err := decode(r.secret)
	if err != nil {
		t.Fatal(err)
	}
	v = restored.Entries[v.Mapping.MappingID]
	if v.EvidenceGap == nil || !v.EvidenceGap.IsZero() || fits(q.App, restored, 1) {
		t.Fatal("zero-time capacity fence lost on restart")
	}
	o.Coverage.Runtime = false
	d.Endpoints = nil
	v.inspect(o, true)
	if v.EvidenceGap == nil {
		t.Fatal("partial observation cleared capacity fence")
	}
	o.Coverage.Runtime = true
	v.inspect(o, true)
	if v.EvidenceGap != nil || !fits(q.App, restored, 1) {
		t.Fatal("complete shrink failed to release capacity")
	}
}

func TestDynamicCompactedStop(t *testing.T) {
	v, o := dynamicObservation(t)
	v.inspect(o, true)
	gap := time.Unix(15, 0).UTC()
	v.EvidenceGap = &gap
	d := &o.Mappings[0]
	d.Phase, d.Reasons = "Stopped", nil
	d.Deviations = []gateway.Deviation{{Withdrawal: "Pending"}}
	f := mapping.Facts{Observation: o, Revision: *o.Revision, Decisions: map[string]string{v.Mapping.MappingID: "Allow"}}
	blocked := func() {
		t.Helper()
		v.inspect(o, true)
		if v.EvidenceGap == nil || v.restorable(f) {
			t.Fatal("unresolved stop lost its capacity fence")
		}
	}
	blocked()
	d.Deviations[0].Withdrawal = "Verified"
	d.Endpoints = []gateway.Endpoint{dynamicAttempt("2001:db8::1", "15", 15)}
	blocked()
	d.Endpoints = nil
	o.Coverage.Runtime = false
	blocked()
	o.Coverage.Runtime = true
	v.inspect(o, true)
	if v.EvidenceGap != nil || len(v.Deviations) != 1 || !v.restorable(f) {
		t.Fatal("verified deviation must remain visible without preventing restore")
	}
}

func TestDynamicWaitingProjectionCapacity(t *testing.T) {
	_, q, r := firewallCycle(t)
	v, _ := dynamicObservation(t)
	r.Format = 3
	id := v.Mapping.MappingID
	r.Entries[id] = v
	r.Entries["other"] = &responsibility{}
	project := func(n int) api.NATMappingStatus {
		s := api.NATMappingStatus{
			Decisions: []api.Decision{{MappingID: id}, {MappingID: "other", Reason: "Existing"}},
			Mappings:  []api.MappingResult{{MappingID: id}, {MappingID: "other", Endpoints: []api.EndpointResult{{Address: "192.0.2.1"}}}},
		}
		for i := 1; i <= n; i++ {
			s.Mappings[0].Waiting = append(s.Mappings[0].Waiting, api.WaitingEntry{Address: fmt.Sprintf("2001:db8::%x", i), Reason: "CapacityExceeded"})
		}
		r.limitProjection(q.App, &s)
		return s
	}
	s := project(20000)
	if s.Reason != "CapacityExceeded" || s.Decisions[0].Eligible != "Unknown" || len(s.Mappings[0].Waiting) != 0 ||
		len(s.Mappings[1].Endpoints) != 1 || s.Decisions[1].Reason != "Existing" {
		t.Fatal("waiting overflow leaked a prefix or discarded unrelated static detail")
	}
	if s := project(1); s.Reason != "" || len(s.Mappings[0].Waiting) != 1 {
		t.Fatal("waiting projection did not recover")
	}
}
