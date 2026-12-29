package controller

import (
	"context"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/mapping"

	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (e *Engine) canReserve(ctx context.Context, c mapping.Candidate, service client.ObjectKey) bool {
	return e.validRequester(c, service) && e.Read(ctx).allowsReservation(e.Controller, c, service)
}

func (e *Engine) validRequester(c mapping.Candidate, service client.ObjectKey) bool {
	return e.ClaimAccess && claim.ValidRequester(e.Controller) && c.Owner.ServiceUID != "" && service.Name != ""
}

func (s Snapshot) allowsReservation(controller string, c mapping.Candidate, service client.ObjectKey) bool {
	return s.Current && s.claimRequester == controller && s.Policy.ClaimOwner(c.Owner.Class, c.Mapping.TargetAddress, service.Namespace) &&
		s.Policy.ReservationMode(c.Owner.Class) == "Cooperative"
}

// Called under the single writer's serialization. Never wait for LB status.
func (e *Engine) reserveEntry(ctx context.Context, db inventory, a *api.NATMapping, p mapping.Plan, slots int64, current func() bool) error {
	r := db[p.Owner.MappingUID]
	ref, ok := db.share(p.Candidate)
	if !ok || !e.claimReady(ctx, db) || !started(a, r) || !current() || !e.endpointSafe(ctx, endpointName(p.Candidate)) {
		return nil
	}
	if p.Reservation == "Cooperative" && !e.canReserve(ctx, p.Candidate, target(a)) {
		return nil
	}
	id := p.Mapping.MappingID
	v := r.Entries[id]
	x, err := e.lookupClaim(ctx, p.Candidate)
	if err != nil {
		return nil
	}
	if v == nil {
		v = &responsibility{Candidate: p.Candidate, Generation: a.Generation, Policy: p.PolicyVersion, Service: target(a)}
		if p.Reservation == "Cooperative" {
			if ref != nil {
				if !e.ownsClaim(x) || ref.Service != v.Service || ref.RenewID != "" || !ref.matchesClaim(x) || x.DeletionTimestamp != nil || releasing(x) || x.Annotations[termKey] != e.writer.term {
					return nil
				}
				if ref.Owner.MappingUID != r.AppUID {
					// A late first write is inert. A late second write can be
					// fenced by changing the receiving Secret's version.
					r.Join = endpointName(p.Candidate) + "/" + fresh()
					if err := checkCapacity(a, r, slots, 0); err != nil {
						r.Join = ""
						return err
					}
					if err = e.persist(ctx, r); err != nil {
						return err
					}
					r.Join = ""
					if !current() || !e.writer.check(ctx) {
						return errSync
					}
				}
			} else if x != nil {
				return nil
			}
			v.initializeReservation(e.Controller, ref)
		} else if x != nil {
			return nil
		}
		r.Entries[id] = v
		if err := checkCapacity(a, r, slots, 0); err != nil {
			delete(r.Entries, id)
			return err
		}
		r.setSource(id, p.DeclarationSource())
		if err = e.persist(ctx, r); err != nil {
			return err
		}
	}
	if v.Reservation == "Independent" {
		return nil
	}
	if v.Requester != e.Controller || !v.claimSpec().ValidTarget() || v.Intent != "Reserve" {
		return nil
	}
	if x == nil {
		if !current() || !v.beginClaimCreate(time.Now()) {
			return nil
		}
		if err := checkCapacity(a, r, slots, 0); err != nil {
			v.Creating = false
			return err
		}
		if err = e.persist(ctx, r); err != nil {
			return err
		}
		admitted := e.admissionAllowed(ctx)
		if !admitted || !current() || !e.canReserve(ctx, v.Candidate, v.Service) || !e.writer.check(ctx) {
			v.cancelClaimCreate(time.Time{})
			if err := e.persist(ctx, r); err != nil {
				return err
			}
			if !admitted {
				return errSync // Stop preparing other mappings in this cycle.
			}
			return nil
		}
		obj := &claim.VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(p.Candidate), Finalizers: []string{finalizer}, Annotations: map[string]string{unstarted: "v1", termKey: e.writer.term, purpose: r.Gateway}}, Spec: v.claimSpec()}
		createErr := e.Writer.Create(ctx, obj)
		if errors.IsForbidden(createErr) || errors.IsInvalid(createErr) {
			// A definitive admission rejection rules out a delayed create.
			v.cancelClaimCreate(time.Now().UTC().Add(30 * time.Second))
			return e.persist(ctx, r)
		}
		x, err = e.lookupClaim(ctx, p.Candidate)
		if err != nil || x == nil {
			return errSync
		}
	}
	return e.bindClaim(ctx, r, v, &claimObservation{claim: x})
}

func (e *Engine) canUseReservation(ctx context.Context, v *responsibility) bool {
	return e.reservationReason(ctx, v, true) == ""
}

func (e *Engine) reservationReason(ctx context.Context, v *responsibility, write bool) string {
	if v.Invalidated {
		return "ClaimInvalidated"
	}
	if v.Cleaning || !e.endpointSafe(ctx, endpointName(v.Candidate)) {
		return "Cleaning"
	}
	if !e.claimReady(ctx, nil) {
		return "ClaimUnavailable"
	}
	if why := v.pendingClaimReason(); why != "" {
		return why
	}
	x, err := e.lookupClaim(ctx, v.Candidate)
	if err != nil {
		return "ClaimUnavailable"
	}
	if v.Reservation != "Independent" && (write || v.Version == "") && !e.canReserve(ctx, v.Candidate, v.Service) {
		return "ClaimOwnerUnknown"
	}
	return e.claimReason(v, x, write)
}

func (v *responsibility) pendingClaimReason() string {
	if v.Creating {
		return "ClaimCreateUnknown"
	}
	if v.RenewID != "" {
		return "ClaimPending"
	}
	return ""
}

func (e *Engine) claimReason(v *responsibility, x *claim.VIPReservationClaim, write bool) string {
	if v.Reservation == "Independent" {
		if x != nil {
			return "ClaimConflict"
		}
		return ""
	}
	if x == nil && v.ReservationUID == "" {
		if !v.RetryAfter.IsZero() {
			return "ClaimCreateRejected"
		}
		return "ClaimPending"
	}
	if !e.ownsClaim(x) || !v.matchesClaim(x) || x.Annotations[termKey] != e.writer.term || releasing(x) {
		return "ClaimConflict"
	}
	if x.DeletionTimestamp != nil && (write || v.Version == "") {
		return "ClaimDeleting"
	}
	return reserveReceiptReason(x)
}

// Project only allowlisted public reasons after the caller verifies identity.
func reserveReceiptReason(x *claim.VIPReservationClaim) string {
	if x == nil || x.Spec.Intent != "Reserve" {
		return "ClaimPending"
	}
	switch x.CurrentResult() {
	case "Reserved":
		return ""
	case "Rejected":
		switch x.Status.Reason {
		case "AllocationMismatch", "OutsideDeployment", "Deleting":
			return "ClaimRejected" + x.Status.Reason
		}
		return "ClaimRejected"
	case "Unknown":
		return "ClaimUnknown"
	case "Invalidated":
		return "ClaimInvalidated"
	default:
		return "ClaimPending"
	}
}
