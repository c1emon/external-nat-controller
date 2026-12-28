package controller

import (
	"fmt"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestDynamicRetiredAttempt(t *testing.T) {
	_, _, r := firewallCycle(t)
	v, o := dynamicObservation(t)
	r.Format = 3
	r.Entries[v.Mapping.MappingID] = v
	d := &o.Mappings[0]
	a := dynamicAttempt("2001:db8::1", "12", 12)
	b := dynamicAttempt("2001:db8::2", "15", 15)
	c := dynamicAttempt("2001:db8::3", "15", 15)
	d.Reasons, d.Endpoints = nil, []gateway.Endpoint{b}
	o.Coverage.Runtime = false
	v.inspect(o, false)
	if v.EndpointVersion != "15" || v.CompleteThrough != "" {
		t.Fatal("partial observation closed the inventory")
	}
	o.Coverage.Runtime = true
	d.Endpoints = []gateway.Endpoint{a, b, c}
	if ev := v.inspect(o, true); ev.Uncertain || len(ev.Entries) != 3 {
		t.Fatal("partial observation hid an older address or a shared transaction version")
	}
	d.Endpoints = nil
	d.Reasons = []string{"WaitingForAddress"}
	v.inspect(o, true)
	if v.CompleteThrough != "15" || len(v.History) != 0 || v.Withdrawn {
		t.Fatal("complete empty declaration lost its retained version or ownership")
	}
	v.CompleteThrough = "16"
	if r.valid() {
		t.Fatal("journal allowed a complete inventory beyond the cleanup fence")
	}
	v.CompleteThrough = "15"
	var err error
	r.secret.Data, err = encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	r, err = decode(r.secret)
	if err != nil {
		t.Fatal(err)
	}
	v = r.Entries[v.Mapping.MappingID]
	d.Reasons, d.Endpoints = nil, []gateway.Endpoint{a}
	o.Coverage.Declarations = false
	v.negative(o)
	o.Coverage.Declarations = true
	for range 2 {
		v.inspect(o, true)
		x := v.mappingResult(mapping.Facts{Observation: o, Revision: *o.Revision}, api.Decision{Eligible: "True", Reason: "Existing"})
		if x.Reason != "PendingVerification" || len(x.Endpoints) != 0 || len(v.History) != 0 {
			t.Fatal("replayed attempt was readmitted after restart")
		}
	}
	d.Endpoints = []gateway.Endpoint{dynamicAttempt(a.Address, "16", 12)}
	if ev := v.inspect(o, true); ev.Uncertain || len(v.History) != 1 || v.History[0].Runtime != mapping.Yes {
		t.Fatal("same-second replacement rejected")
	}
	v.Cleaning = true
	v.register(&operation{Kind: "Delete", Expected: "16", Pending: true})
	v.withdraw(o, true)
	if v.Withdrawn {
		t.Fatal("active declaration permitted handoff")
	}
	o.Mappings = nil
	v.inspect(o, false)
	v.withdraw(o, true)
	if !v.clearForHandoff(o) || len(v.History) != 0 {
		t.Fatal("complete cleanup blocked by retired attempts")
	}
}

func TestDynamicProvisionalScope(t *testing.T) {
	v, o := dynamicObservation(t)
	d := &o.Mappings[0]
	d.Reasons = nil
	o.Coverage.Declarations = false
	ep := dynamicAttempt("2001:db8::1", "25", 25)
	ep.Runtime.Result = "Mismatch"
	d.Endpoints = []gateway.Endpoint{ep}
	d.BaseRevision = "9"
	v.negative(o)
	d.BaseRevision = v.Base
	d.Mapping.TargetPort++
	v.negative(o)
	d.Mapping = v.Mapping
	d.Mapping.MappingID = "other"
	v.negative(o)
	d.Mapping = v.Mapping
	if len(v.Op.Provisional) != 0 || !v.currentVersion("24") {
		t.Fatal("foreign observation fenced this write")
	}
	v.negative(o)
	d.MappingVersion = "12"
	o.Coverage.Declarations = true
	d.Endpoints[0].Runtime.Result = "Match"
	v.inspect(o, true)
	if len(v.Op.Provisional) > 0 || len(v.History) != 1 || v.History[0].Runtime != mapping.Yes {
		t.Fatal("negative fact leaked into a different logical version")
	}
}

func TestDynamicProvisionalDeleteFence(t *testing.T) {
	v, o := dynamicObservation(t)
	v.Cleaning = true
	v.register(&operation{ID: "delete", Term: "term", Round: "next", Kind: "Delete", Expected: "15", Pending: true})
	o.Coverage.Declarations = false
	d := &o.Mappings[0]
	d.Reasons = nil
	d.Endpoints = []gateway.Endpoint{dynamicAttempt("2001:db8::1", "25", 25)}
	v.negative(o)
	if len(v.CreateOp.Provisional) != 0 || v.EndpointVersion != "25" {
		t.Fatal("partial match should supply only a version fence")
	}
	o.Coverage.Declarations, o.Mappings = true, nil
	*o.Revision = "24"
	v.withdraw(o, true)
	if v.Withdrawn {
		t.Fatal("older read discharged a possible Create")
	}
	*o.Revision = "26"
	v.withdraw(o, true)
	if !v.Withdrawn || len(v.CreateOp.Provisional) != 0 {
		t.Fatal("complete withdrawal did not retire the provisional facts")
	}
	*o.Revision = "24"
	if v.clearForHandoff(o) {
		t.Fatal("stale post-delete read allowed handoff")
	}
}

func TestDynamicPartialEmptyDeclarationFencesDelete(t *testing.T) {
	v, o := dynamicObservation(t)
	v.Cleaning = true
	v.register(&operation{Kind: "Delete", Expected: "15", Pending: true})
	o.Coverage.Declarations = false
	o.Mappings[0].MappingVersion = "25"
	v.negative(o)
	o.Coverage.Declarations, o.Mappings = true, nil
	*o.Revision = "24"
	v.withdraw(o, true)
	if v.Version != "" || v.Withdrawn || v.clearForHandoff(o) {
		t.Fatal("stale absence overrode an unconfirmed empty declaration")
	}
}

func TestDynamicProvisionalCompaction(t *testing.T) {
	_, _, r := firewallCycle(t)
	v, o := dynamicObservation(t)
	r.Format = 3
	r.Entries[v.Mapping.MappingID] = v
	var err error
	r.secret.Data, err = encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	d := &o.Mappings[0]
	d.Reasons = nil
	o.Coverage.Declarations = false
	for i := 1; i <= 5000; i++ {
		ep := dynamicAttempt(fmt.Sprintf("2001:db8::%x", i), "25", 25)
		ep.Runtime.Result = "Missing"
		d.Endpoints = append(d.Endpoints, ep)
	}
	v.negative(o)
	p := v.Op.Provisional[d.MappingVersion]
	if p == nil || len(p.History) != len(d.Endpoints) {
		t.Fatal("missing provisional history")
	}
	p.History[0].Commit = mapping.Yes
	if r.valid() {
		t.Fatal("recovered positive provisional evidence")
	}
	p.History[0].Commit = mapping.No
	if err := r.reserveCleanup(); err != nil || p.Gap == nil || p.Gap.Unix() != 25 || len(p.History) > 0 || v.currentVersion("24") || !r.valid() {
		t.Fatal("compaction lost provisional fence", err)
	}
	restart := func() {
		t.Helper()
		r.secret.Data, err = encode(r.journal)
		if err != nil {
			t.Fatal(err)
		}
		r, err = decode(r.secret)
		if err != nil {
			t.Fatal(err)
		}
		v = r.Entries[v.Mapping.MappingID]
	}
	restart()
	o.Coverage.Declarations = true
	for i := range d.Endpoints {
		d.Endpoints[i].Runtime.Result = "Match"
	}
	v.inspect(o, false)
	if err := r.reserveCleanup(); err != nil || v.EvidenceGap == nil || v.EvidenceGap.Unix() != 25 {
		t.Fatal("second compaction lost the promoted invalidation time", err)
	}
	restart()
	d.Endpoints = d.Endpoints[:1]
	v.inspect(o, true)
	if v.EvidenceGap == nil || v.Version != d.MappingVersion || v.History[0].Runtime == mapping.Yes {
		t.Fatal("same-time match cleared a compacted provisional negative")
	}
}

func TestDynamicLostReceiptContrary(t *testing.T) {
	for _, kind := range []string{"Create", "Restore"} {
		t.Run(kind, func(t *testing.T) {
			_, _, r := firewallCycle(t)
			v, o := dynamicObservation(t)
			r.Format = 3
			r.Entries[v.Mapping.MappingID] = v
			d := &o.Mappings[0]
			d.Reasons = nil
			if kind == "Restore" {
				d.Phase = "Stopped"
				v.inspect(o, true)
				v.register(&operation{ID: "restore", Term: "term", Round: "next", Kind: kind, Expected: "20", Pending: true})
				d.Phase, d.BaseRevision, d.MappingVersion = "Active", "20", "21"
			}
			old := v.Version
			o.Coverage.Declarations = false
			ep := dynamicAttempt("2001:db8::1", "25", 25)
			ep.Runtime.Result = "Missing"
			d.Endpoints = []gateway.Endpoint{ep}
			if ev := v.inspect(o, false); ev.Accepted != mapping.Unknown || v.Version != old || !v.Op.Pending {
				t.Fatal("partial declaration advanced acceptance")
			}
			var err error
			r.secret.Data, err = encode(r.journal)
			if err != nil {
				t.Fatal(err)
			}
			recovered, err := decode(r.secret)
			if err != nil {
				t.Fatal(err)
			}
			v = recovered.Entries[v.Mapping.MappingID]
			if v.currentVersion("24") || !v.currentVersion("25") {
				t.Fatal("lost provisional cleanup fence")
			}
			o.Coverage.Declarations = true
			d.Endpoints[0].Runtime.Result = "Match"
			d.Endpoints = append(d.Endpoints, dynamicAttempt("2001:db8::2", "26", 25))
			for _, want := range []int64{1, 2} {
				v.inspect(o, true)
				x := v.mappingResult(mapping.Facts{Revision: *o.Revision, Observation: o}, api.Decision{Eligible: "True", Reason: "Existing"})
				got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{x}})
				if got.Confirmed != want || v.Version != d.MappingVersion || v.Op.Pending {
					t.Fatalf("confirmed %d, want %d after acceptance", got.Confirmed, want)
				}
				newer := time.Unix(26, 0).UTC()
				d.Endpoints[0].Runtime.CheckedAt = &newer
			}
		})
	}
}

func TestDynamicWaitingWithOldMatch(t *testing.T) {
	for _, tc := range []struct {
		family, reason string
		confirmed      int64
	}{
		{"IPv4", "Stabilizing", 0},
		{"IPv4", "WaitingForAddress", 0},
		{"IPv6", "Stabilizing", 1},
	} {
		t.Run(tc.family+"/"+tc.reason, func(t *testing.T) {
			v, o := dynamicObservation(t)
			d := &o.Mappings[0]
			addr := "2001:db8::1"
			if tc.family == "IPv4" {
				addr = "203.0.113.1"
				v.Mapping.Family, v.Mapping.TargetAddress = tc.family, "192.0.2.42"
				var err error
				v.Mapping, err = mapping.Identify(v.Owner, v.Mapping)
				if err != nil {
					t.Fatal(err)
				}
				d.Mapping = v.Mapping
			}
			d.Reasons = nil
			d.Endpoints = []gateway.Endpoint{dynamicAttempt(addr, "12", 12)}
			v.inspect(o, true)
			d.Reasons = []string{tc.reason}
			ev := v.inspect(o, true)
			x := v.mappingResult(mapping.Facts{Revision: *o.Revision, Observation: o}, api.Decision{Eligible: "True", Reason: "Existing"})
			got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{x}})
			if ev.Accepted != mapping.Yes || got.Confirmed != tc.confirmed || got.Attempted != 1 ||
				tc.family == "IPv4" && (ev.CompleteSet || !ev.Uncertain || got.State == "Ready") {
				t.Fatalf("unexpected waiting evidence %+v, result %+v", ev, got)
			}
		})
	}
}

func TestDynamicRestoreRetainsPartialVersionFence(t *testing.T) {
	v, o := dynamicObservation(t)
	d := &o.Mappings[0]
	d.Reasons, d.Phase = nil, "Stopped"
	v.inspect(o, true)
	v.register(&operation{Kind: "Restore", Expected: "20", Pending: true})
	d.BaseRevision, d.MappingVersion, d.Phase = "20", "21", "Active"
	d.Endpoints = []gateway.Endpoint{dynamicAttempt("2001:db8::1", "25", 25)}
	o.Coverage.Declarations = false
	v.inspect(o, false)
	d.Endpoints = nil
	o.Coverage.Declarations = true
	v.inspect(o, true)
	if v.Op.Pending || v.Version != "21" || v.currentVersion("24") || !v.currentVersion("25") {
		t.Fatal("restore lost the high water mark of an already retired attempt")
	}
}
