package controller

import (
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestClaimStateTransitions(t *testing.T) {
	_, _, prior := existingMapping()
	v := responsibility{Candidate: prior.Candidate, Service: prior.Service}
	v.Reservation = "Cooperative"
	v.Owner.Class = mapping.IncusClass
	v.Service.Name, v.Service.Namespace = "web", "default"
	v.initializeReservation(policySA, nil)
	now := time.Now()
	id := v.RequestID
	if id == "" || !v.beginClaimCreate(now) || v.beginClaimCreate(now) {
		t.Fatal("duplicate dispatch")
	}
	v.cancelClaimCreate(now.Add(time.Second))
	if v.beginClaimCreate(now) || !v.beginClaimCreate(now.Add(time.Second)) || v.RequestID != id {
		t.Fatal("backoff or ID changed")
	}
	x := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), UID: "uid", Generation: 1, Finalizers: []string{finalizer}, Annotations: map[string]string{purpose: "edge"}}, Spec: v.claimSpec()}
	if v.observeClaimIdentity(x, "other") || !v.Creating || !v.observeClaimIdentity(x, "edge") || !v.matchesClaim(x) || v.beginClaimCreate(now) {
		t.Fatal("creation correlation")
	}
	shared := responsibility{Candidate: v.Candidate, Service: v.Service}
	shared.initializeReservation(policySA, &v)
	if !sameReservationIdentity(&v, &shared) {
		t.Fatal("shared request lost identity")
	}

	v.invalidateReservation()
	if v.readyForRenewal() {
		t.Fatal("renewed before withdrawal")
	}
	v.Withdrawn = true
	if !v.readyForRenewal() || !v.stageRenewal() || v.stageRenewal() {
		t.Fatal("unstable renewal")
	}
	x.Spec.RequestID = v.RenewID
	x.Generation++
	for name, damage := range map[string]func(*responsibility){
		"lost original ID":  func(r *responsibility) { r.RequestID = "" },
		"reused request ID": func(r *responsibility) { r.RequestID = r.RenewID },
		"late risk":         func(r *responsibility) { r.ScopedRisk = []string{"*"} },
		"unknown":           func(r *responsibility) { r.RiskUnknown = true },
		"pending delete":    func(r *responsibility) { r.Op = &operation{Pending: true} },
		"pending create":    func(r *responsibility) { r.CreateOp = &operation{Pending: true} },
		"unreported review": func(r *responsibility) { r.Review = &cleanupReview{ConfirmedBy: "user"} },
		"not invalidated":   func(r *responsibility) { r.Invalidated = false },
		"UID changed":       func(r *responsibility) { r.ReservationUID = "other" },
	} {
		r := v
		damage(&r)
		original := r.RequestID
		if r.observeClaimIdentity(x, "edge") || r.RequestID != original || r.RenewID != v.RenewID {
			t.Error(name)
		}
	}
	retry := v.RenewID
	if !v.observeClaimIdentity(x, "edge") || v.RequestID != retry || !v.matchesClaim(x) || v.Invalidated || v.Cleaning || v.Withdrawn || v.RenewID != "" {
		t.Fatal("renewal did not converge")
	}
	when := meta.Now()
	x.DeletionTimestamp = &when
	x.Generation++
	if !v.observeClaimIdentity(x, "edge") || !v.matchesClaim(x) || v.RequestGeneration != 2 || v.ReservationGeneration != 3 {
		t.Fatal("deletion changed request identity")
	}
}
