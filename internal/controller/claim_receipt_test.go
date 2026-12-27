package controller

import (
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func TestReserveReceiptReason(t *testing.T) {
	x := &VIPReservationClaim{}
	x.UID = "claim"
	x.Generation = 3
	x.Spec.Intent, x.Spec.RequestID = "Reserve", "original"
	for _, tc := range []struct{ result, reason, want string }{
		{"Reserved", "", ""},
		{"Pending", "", "ClaimPending"},
		{"Unknown", "PreviouslyReserved", "ClaimUnknown"},
		{"Unknown", "ReserveHistoryUnknown", "ClaimUnknown"},
		{"Rejected", "OutsideDeployment", "ClaimRejectedOutsideDeployment"},
		{"Rejected", "private content", "ClaimRejected"},
		{"Invalidated", "", "ClaimInvalidated"},
		{"Released", "", "ClaimPending"},
	} {
		x.Status = VIPReservationClaimStatus{RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation, Result: tc.result, Reason: tc.reason}
		if got := reserveReceiptReason(x); got != tc.want {
			t.Error(tc.result, got)
		}
		x.Status.ObservedGeneration--
		if reserveReceiptReason(x) != "ClaimPending" {
			t.Error("stale generation", tc.result)
		}
		x.Status.ObservedGeneration++
		x.Status.RequestID = "previous"
		if reserveReceiptReason(x) != "ClaimPending" {
			t.Error("stale ID", tc.result)
		}
	}
}

func TestClaimFailureLabels(t *testing.T) {
	group := claimGV.WithResource("vipreservationclaims").GroupResource()
	private := errors.New("private content")
	for _, tc := range []struct {
		err  error
		want string
	}{
		{apierrors.NewForbidden(group, "object", private), "access-denied"},
		{apierrors.NewConflict(group, "object", private), "conflict"},
		{apierrors.NewNotFound(group, "object"), "not-found"},
		{private, "unavailable"},
	} {
		if got := claimFailure(tc.err); got != tc.want {
			t.Error(got)
		}
	}
}
