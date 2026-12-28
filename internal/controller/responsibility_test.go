package controller

import (
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestDeniedPreparationRequiresClearEvidence(t *testing.T) {
	v := responsibility{Candidate: candidates()[0].Choices[0].Options[0]}
	rev, off := "7", false
	o := gateway.Observation{
		Header:     gateway.Header{APIVersion: "v1", Revision: &rev},
		Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off},
	}
	f := mapping.Facts{Revision: rev, Observation: o, Status: gateway.Status{Protection: o.Protection},
		Decisions: map[string]string{v.Mapping.MappingID: "Deny"}}
	if !v.deniedPreparation(f) {
		t.Fatal("never-dispatched preparation cannot exit on explicit denial")
	}
	for name, block := range map[string]func(*responsibility, *mapping.Facts){
		"accepted": func(v *responsibility, _ *mapping.Facts) { v.Base, v.Version = "1", "2" },
		"pending": func(v *responsibility, _ *mapping.Facts) {
			v.register(&operation{Kind: "Create", Expected: "1", Pending: true})
		},
		"claim creation": func(v *responsibility, _ *mapping.Facts) { v.Creating = true },
		"unresolved":     func(v *responsibility, _ *mapping.Facts) { v.RiskUnknown = true },
		"stale":          func(_ *responsibility, f *mapping.Facts) { f.Revision = "8" },
		"incomplete":     func(_ *responsibility, f *mapping.Facts) { f.Observation.Coverage.Risks = false },
		"protection":     func(_ *responsibility, f *mapping.Facts) { f.Status.Protection.Complete = false },
		"declaration": func(v *responsibility, f *mapping.Facts) {
			f.Observation.Mappings = []gateway.Declaration{{Mapping: v.Mapping}}
		},
		"first read": func(v *responsibility, f *mapping.Facts) {
			first := f.Observation
			first.Mappings = []gateway.Declaration{{Mapping: v.Mapping}}
			f.Additional = &first
		},
	} {
		entry, facts := v, f
		block(&entry, &facts)
		if entry.deniedPreparation(facts) {
			t.Error("unsafe exit", name)
		}
	}
}

func TestWithdrawPendingCreate(t *testing.T) {
	v := responsibility{Candidate: candidates()[0].Choices[0].Options[0], Base: "1",
		Op: &operation{Kind: "Create", Expected: "1", Pending: true}}
	rev := "2"
	off := false
	o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev},
		Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off}}
	v.withdraw(o, true)
	if v.Withdrawn || !v.needsFence() {
		t.Fatal("empty read must not resolve a pending create")
	}
	v.CreateOp = v.Op
	v.Op = &operation{Kind: "Delete", Expected: "2", Pending: true}
	v.withdraw(o, true)
	if v.Withdrawn || !v.needsFence() {
		t.Fatal("same revision authorized withdrawal")
	}
	rev = "3"
	v.withdraw(o, false)
	if v.Withdrawn || !v.needsFence() {
		t.Fatal("writer exclusion was not established")
	}
	o.Coverage.Runtime = false
	v.withdraw(o, true)
	if v.Withdrawn || !v.Op.Pending || !v.CreateOp.Pending {
		t.Fatal("lost pending operation without a complete exclusive read")
	}
	o.Coverage.Runtime = true
	v.withdraw(o, true)
	if !v.Withdrawn || !v.Cleaning || v.Op.Pending || v.CreateOp.Pending {
		t.Fatal("both operations must be resolved before handoff")
	}
}

func TestLocalWithdrawalBlocks(t *testing.T) {
	for _, v := range []responsibility{
		{Cleaning: true, Creating: true}, {Cleaning: true, RiskUnknown: true}, {},
	} {
		v.withdraw(gateway.Observation{}, false)
		if v.Withdrawn {
			t.Fatal("premature local withdrawal")
		}
	}
	v := responsibility{Cleaning: true}
	v.withdraw(gateway.Observation{}, false)
	if !v.Withdrawn {
		t.Fatal("unused reservation not released")
	}
}

func TestOperationRollback(t *testing.T) {
	v := responsibility{}
	create := &operation{Kind: "Create", Expected: "3", Pending: true}
	undo := v.register(create)
	if v.Op != create || v.Base != "3" {
		t.Fatal("creation not registered")
	}
	undo()
	if v.Op != nil || v.Base != "" || v.CreateOp != nil {
		t.Fatal("create rollback")
	}

	v.register(create)
	del := &operation{Kind: "Delete", Expected: "4", Pending: true}
	undo = v.register(del)
	if v.Op != del || v.CreateOp != create || v.Base != "3" {
		t.Fatal("fence lost the original base")
	}
	undo()
	if v.Op != create || v.CreateOp != nil || v.Base != "3" || !v.needsFence() {
		t.Fatal("fence rollback")
	}
}

func TestReceiptBeforePendingClear(t *testing.T) {
	now := time.Unix(100, 0)
	version := "2"
	for _, tc := range []struct {
		name, outcome  string
		effects        []string
		err            error
		finish, retire bool
	}{
		{name: "accepted", outcome: "Accepted", finish: true},
		{name: "incomplete", outcome: "Accepted", err: gateway.ErrProtocol},
		{name: "rejected", outcome: "Rejected", retire: true},
		{name: "effects", outcome: "Failed", effects: []string{"RecoveryBlocked"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := responsibility{Candidate: candidates()[0].Choices[0].Options[0]}
			v.register(&operation{Kind: "Create", Expected: "1", Pending: true})
			result := gateway.Result{MappingID: v.Mapping.MappingID, Operation: "Create", Outcome: tc.outcome, Effects: tc.effects}
			if tc.outcome == "Accepted" {
				result.MappingVersion = &version
			}
			out := gateway.Receipt{Results: []gateway.Result{result}}
			if v.recordReceipt(out, tc.err, now) != tc.finish {
				t.Fatal("wrong completion decision")
			}
			if tc.retire {
				if v.Op != nil || v.Base != "" || v.Rejection != tc.outcome || !v.RetryAfter.Equal(now.Add(30*time.Second)) {
					t.Fatal("lost per-entry retry")
				}
				return
			}
			if v.Op == nil || !v.Op.Pending || v.Base != "1" || v.Op.Outcome != tc.outcome {
				t.Fatal("receipt must remain pending until persisted")
			}
			if tc.finish && v.Version != version || !tc.finish && v.Version != "" {
				t.Fatal("unexpected acceptance")
			}
		})
	}
}
