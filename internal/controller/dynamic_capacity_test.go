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

func TestDynamicCompactedExitReplay(t *testing.T) {
	for _, baseline := range []string{"complete-first-read", "partial-first-read"} {
		t.Run(baseline, func(t *testing.T) {
			_, _, r := firewallCycle(t)
			v, o := dynamicObservation(t)
			id := v.Mapping.MappingID
			r.Entries[id] = v
			restart := func() {
				t.Helper()
				var err error
				r.secret.Data, err = encode(r.journal)
				if err != nil {
					t.Fatal(err)
				}
				r, err = decode(r.secret)
				if err != nil {
					t.Fatal(err)
				}
				v = r.Entries[id]
			}
			d := &o.Mappings[0]
			a := dynamicAttempt("2001:db8::1", "12", 12)
			b := dynamicAttempt("2001:db8::2", "15", 15)
			c := dynamicAttempt("2001:db8::3", "15", 15)
			d.Reasons, d.Endpoints = nil, []gateway.Endpoint{a}
			o.Coverage.Runtime = baseline == "complete-first-read"
			v.inspect(o, true)
			restart()
			d.Endpoints = []gateway.Endpoint{a, b}
			o.Coverage.Runtime = false
			v.inspect(o, true)
			restart()
			if (v.CompleteThrough != "") != (baseline == "complete-first-read") || len(v.History) != 2 {
				t.Fatal("partial read changed the inventory baseline or lost an attempt")
			}
			o.Coverage.Runtime = true
			// B exits. Another address from the same transaction and A
			// are still present in the inventory that no longer fits.
			d.Endpoints = []gateway.Endpoint{a, c}
			for i := 1; i <= 5000; i++ {
				d.Endpoints = append(d.Endpoints, dynamicAttempt(fmt.Sprintf("2001:db8:1::%x", i), "16", 16))
			}
			full := d.Endpoints
			for range 2 {
				v.inspect(o, true)
				if err := r.reserveCleanup(); err != nil || v.EvidenceGap == nil {
					t.Fatal("expected compaction", err)
				}
				restart()
				if len(v.CompactedExits) != 1 || v.CompactedExits[0].Address.String() != b.Address {
					t.Fatal("repeated overflow lost or duplicated the exit")
				}
				// A partial read between compactions cannot re-add B.
				d.Endpoints = []gateway.Endpoint{b}
				o.Coverage.Declarations = false
				v.negative(o)
				restart()
				d.Endpoints, o.Coverage.Declarations = full, true
			}
			checkCompactedCleanup(t, *v, o)
			d.Endpoints = []gateway.Endpoint{a, b, c}
			for range 2 {
				ev := v.inspect(o, true)
				if !ev.Uncertain || len(v.History) != 2 || v.History[0].Address.String() != a.Address ||
					v.History[1].Address.String() != c.Address || v.History[1].Runtime != mapping.Yes ||
					len(v.CompactedExits) != 0 || v.EvidenceGap != nil || v.CompleteThrough != "16" {
					t.Fatal("accepted retired key or blocked its same-version neighbour")
				}
				restart()
			}
		})
	}
}

func checkCompactedCleanup(t *testing.T, v responsibility, o gateway.Observation) {
	t.Helper()
	restored := v
	restored.restored("16", "17")
	if len(restored.CompactedExits) != 0 || restored.EvidenceGap != nil || restored.CompleteThrough != "" {
		t.Fatal("Restore inherited the old logical version's exits")
	}
	v.Cleaning = true
	v.Op = &operation{Kind: "Delete", Expected: "16", Pending: true}
	o.Mappings = nil
	v.withdraw(o, true)
	if !v.clearForHandoff(o) || v.EvidenceGap != nil || len(v.CompactedExits) != 0 {
		t.Fatal("compaction blocked verified withdrawal")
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
