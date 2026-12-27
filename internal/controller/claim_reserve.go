package controller

import (
	"context"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"

	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (e *Engine) canReserve(ctx context.Context, c mapping.Candidate, service client.ObjectKey) bool {
	if !e.ClaimAccess || !e.validController() || c.Owner.ServiceUID == "" || service.Name == "" {
		return false
	}
	s := e.Read(ctx)
	if !s.Current || !s.Policy.ClaimOwner(c.Owner.Class, c.Mapping.TargetAddress, service.Namespace) {
		return false
	}
	return s.Policy.ReservationMode(c.Owner.Class) == "Cooperative" && s.claimRequester == e.Controller
}

// Called under the single writer's serialization. Never wait for LB status.
func (e *Engine) prepareReservation(ctx context.Context, db inventory, a *api.NATMapping, p mapping.Plan, current func() bool) error {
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
			v.Requester = e.Controller
			v.Intent = "Reserve"
			v.RequestID = fresh()
			if ref != nil {
				if !e.ownsClaim(x) || ref.Service != v.Service || ref.RenewID != "" || !ref.matchesClaim(x) || x.DeletionTimestamp != nil || releasing(x) || x.Annotations[termKey] != e.writer.term {
					return nil
				}
				v.RequestGeneration = ref.RequestGeneration
				v.RequestID = ref.RequestID
				v.ReservationUID = ref.ReservationUID
				v.ReservationGeneration = ref.ReservationGeneration
				if ref.Owner.MappingUID != r.AppUID {
					// A late first write is inert. A late second write can be
					// fenced by changing the receiving Secret's version.
					r.Join = endpointName(p.Candidate) + "/" + fresh()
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
		} else if x != nil {
			return nil
		}
		r.Entries[id] = v
		if !fits(a, r, 0) {
			delete(r.Entries, id)
			return errSync
		}
		if err = e.persist(ctx, r); err != nil {
			return err
		}
	}
	if v.Reservation == "Independent" {
		return nil
	}
	if v.Requester != e.Controller || !v.claimSpec().validTarget() || v.Intent != "Reserve" {
		return nil
	}
	if x == nil {
		if v.Creating || v.ReservationUID != "" || v.RetryAfter.After(time.Now()) || !current() {
			return nil
		}
		v.Creating = true
		if err = e.persist(ctx, r); err != nil {
			return err
		}
		if !current() || !e.canReserve(ctx, v.Candidate, v.Service) || !e.writer.check(ctx) {
			v.Creating = false
			return e.persist(ctx, r)
		}
		obj := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(p.Candidate), Finalizers: []string{finalizer}, Annotations: map[string]string{unstarted: "v1", termKey: e.writer.term, purpose: r.Gateway}}, Spec: v.claimSpec()}
		createErr := e.Writer.Create(ctx, obj)
		if errors.IsForbidden(createErr) || errors.IsInvalid(createErr) {
			// A definitive admission rejection rules out a delayed create.
			v.Creating = false
			v.RetryAfter = time.Now().UTC().Add(30 * time.Second)
			return e.persist(ctx, r)
		}
		x, err = e.lookupClaim(ctx, p.Candidate)
		if err != nil || x == nil {
			return errSync
		}
	}
	return e.bindClaim(ctx, r, v, x)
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
	if v.Creating {
		return "ClaimCreateUnknown"
	}
	if v.RenewID != "" {
		return "ClaimPending"
	}
	x, err := e.lookupClaim(ctx, v.Candidate)
	if err != nil {
		return "ClaimUnavailable"
	}
	if v.Reservation == "Independent" {
		if x != nil {
			return "ClaimConflict"
		}
		return ""
	}
	if (write || v.Version == "") && !e.canReserve(ctx, v.Candidate, v.Service) {
		return "ClaimOwnerUnknown"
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
	switch {
	case claimConfirmed(x, "Reserved"):
		return ""
	case claimConfirmed(x, "Rejected"):
		switch x.Status.Reason {
		case "AllocationMismatch", "OutsideDeployment", "Deleting":
			return "ClaimRejected" + x.Status.Reason
		}
		return "ClaimRejected"
	case claimConfirmed(x, "Unknown"):
		return "ClaimUnknown"
	case claimConfirmed(x, "Invalidated"):
		return "ClaimInvalidated"
	default:
		return "ClaimPending"
	}
}
