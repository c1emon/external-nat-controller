package controller

import (
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
)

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
