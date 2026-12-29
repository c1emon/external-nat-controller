package controller

import (
	"time"

	"external-nat.clemon.icu/controller/internal/claim"
)

// These transitions mutate the existing flat journal in memory. Callers
// must persist the change before dispatching a request or using its result.
func (v *responsibility) initializeReservation(requester string, shared *responsibility) {
	v.Requester, v.Intent = requester, "Reserve"
	if shared == nil {
		v.RequestID = fresh()
		return
	}
	v.RequestID, v.RequestGeneration = shared.RequestID, shared.RequestGeneration
	v.ReservationUID, v.ReservationGeneration = shared.ReservationUID, shared.ReservationGeneration
}

func (v *responsibility) unboundReservation() bool {
	return v.Reservation == "Cooperative" && v.Intent == "Reserve" && v.RequestID != "" &&
		v.ReservationUID == "" && v.ReservationGeneration == 0 && v.RequestGeneration == 0 &&
		v.RenewID == "" && !v.Invalidated && v.Base == "" && v.Version == "" && v.Op == nil && v.CreateOp == nil
}

func (v *responsibility) beginClaimCreate(now time.Time) bool {
	if !v.unboundReservation() || v.Creating || v.Cleaning || v.Withdrawn || v.RetryAfter.After(now) {
		return false
	}
	v.Creating = true
	return true
}

// Only use for a proven non-dispatch or a definitive API rejection.
func (v *responsibility) cancelClaimCreate(retryAfter time.Time) {
	v.Creating, v.RetryAfter = false, retryAfter
}

func (v *responsibility) invalidateReservation() {
	v.Invalidated = true
	v.Cleaning = true
}

// Recheck this even on recovery: device risk may have appeared since the
// renewal was submitted. Never reset an entry that still carries evidence.
func (v *responsibility) readyForRenewal() bool {
	return !v.ModeChanged && v.renewalCorrelatable()
}

// A previously dispatched renewal might arrive after a mode switch. Bind
// that receipt for Release only, without authorizing another Reserve.
func (v *responsibility) renewalCorrelatable() bool {
	return v.Reservation == "Cooperative" && v.Intent == "Reserve" && v.requestBound() &&
		v.RequestID != "" && v.RenewID != v.RequestID &&
		v.ReservationUID != "" && !v.Creating && v.Invalidated && v.Cleaning && v.Withdrawn &&
		!v.risky() && (v.Op == nil || !v.Op.Pending) && (v.CreateOp == nil || !v.CreateOp.Pending) &&
		(v.Review == nil || v.Review.ConfirmedBy == "" || v.Review.Reported)
}

func (v *responsibility) stageRenewal() bool {
	if v.RenewID != "" {
		return false
	}
	v.RenewID = fresh()
	return true
}

// Called only after verifying ownership. Deletion may advance the object
// generation, never the generation at which the request was submitted.
func (v *responsibility) observeClaimIdentity(x *claim.VIPReservationClaim, gateway string) bool {
	if !onlyClaimFinalizer(x) || x.UID == "" || x.Name != endpointName(v.Candidate) {
		return false
	}
	switch {
	case v.Creating:
		if !v.unboundReservation() || !v.claimSpec().Equal(x.Spec) || x.Annotations[purpose] != gateway ||
			!(x.Generation == 1 || x.Generation == 2 && x.DeletionTimestamp != nil) {
			return false
		}
		v.ReservationUID, v.ReservationGeneration = string(x.UID), x.Generation
		v.Creating, v.RequestGeneration = false, 1
	case v.requestBound() && v.ReservationUID == string(x.UID) && x.DeletionTimestamp != nil &&
		v.ReservationGeneration+1 == x.Generation && v.claimSpec().Equal(x.Spec):
		v.ReservationGeneration = x.Generation
	default:
		return v.acceptRenewal(x)
	}
	return true
}

// Both immediate read-back and a later leader use this exact correlation.
func (v *responsibility) acceptRenewal(x *claim.VIPReservationClaim) bool {
	if !v.renewalCorrelatable() || v.RenewID == "" ||
		!onlyClaimFinalizer(x) || x.Name != endpointName(v.Candidate) || releasing(x) ||
		string(x.UID) != v.ReservationUID || !v.nextGeneration(x) {
		return false
	}
	spec := v.claimSpec()
	spec.RequestID = v.RenewID
	if !spec.Equal(x.Spec) {
		return false
	}
	*v = responsibility{
		Candidate: v.Candidate, Generation: v.Generation, Policy: v.Policy, Service: v.Service,
		ModeChanged: v.ModeChanged, Cleaning: v.ModeChanged,
		Requester: v.Requester, Intent: "Reserve", RequestID: v.RenewID, RequestGeneration: v.ReservationGeneration + 1,
		ReservationUID: v.ReservationUID, ReservationGeneration: x.Generation,
	}
	return true
}
