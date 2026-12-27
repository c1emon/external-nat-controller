package controller

import (
	"context"
	"log/slog"
)

func (e *Engine) refreshClaims(ctx context.Context, db inventory) error {
	type request struct {
		uid, id    string
		generation int64
	}
	invalid := map[request]bool{}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation != "Cooperative" {
				continue
			}
			x, err := e.readClaim(ctx, v.Candidate)
			if err == nil && x == nil && v.Creating {
				slog.Warn("Claim creation unresolved; verify original request before recovery", "claim", endpointName(v.Candidate))
			}
			if x != nil && err == nil {
				if err = e.bindClaim(ctx, r, v, x); err != nil {
					return err
				}
			}
			if v.Invalidated && v.ReservationUID != "" && v.RequestGeneration > 0 {
				invalid[request{v.ReservationUID, v.RequestID, v.RequestGeneration}] = true
			}
		}
	}
	for _, r := range db {
		changed := false
		for _, v := range r.Entries {
			if invalid[request{v.ReservationUID, v.RequestID, v.RequestGeneration}] && !v.Invalidated {
				v.invalidateReservation()
				changed = true
			}
		}
		if changed {
			if err := e.persist(ctx, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) bindClaim(ctx context.Context, r *record, v *responsibility, x *VIPReservationClaim) error {
	if !e.ownsClaim(x) || v.Requester != e.Controller || !x.hasOnlyNATFinalizer() || !e.claimReady(ctx, inventory{r.AppUID: r}) {
		return nil
	}
	if v.requestBound() && v.RenewID != "" && v.Withdrawn && v.Invalidated && string(x.UID) == v.ReservationUID && v.nextGeneration(x) {
		spec := v.claimSpec()
		spec.RequestID = v.RenewID
		if spec.equal(x.Spec) {
			v.renewed(x)
			if err := e.persist(ctx, r); err != nil {
				return err
			}
		}
	}
	if v.Creating && v.claimSpec().equal(x.Spec) && x.UID != "" && (x.Generation == 1 || x.Generation == 2 && x.DeletionTimestamp != nil) && x.Annotations[purpose] == r.Gateway {
		v.ReservationUID = string(x.UID)
		v.ReservationGeneration = x.Generation
		v.Creating = false
		v.RequestGeneration = 1
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if v.requestBound() && x.DeletionTimestamp != nil && v.ReservationGeneration+1 == x.Generation && v.ReservationUID == string(x.UID) && v.claimSpec().equal(x.Spec) {
		v.ReservationGeneration = x.Generation
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if !v.matchesClaim(x) {
		return nil
	}
	if claimConfirmed(x, "Invalidated") && !v.Invalidated {
		v.invalidateReservation()
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if e.watchReady() && x.Annotations[termKey] != e.writer.term && x.Annotations[termKey] != "" {
		x.Annotations[termKey] = e.writer.term
		return e.tryClaimUpdate(ctx, x)
	}
	return nil
}

// After all dependencies are marked and the last original entry is
// withdrawn, renew a still wanted endpoint without inheriting its status.
func (e *Engine) renewClaim(ctx context.Context, r *record, v *responsibility, current func() bool) error {
	x, err := e.lookupClaim(ctx, v.Candidate)
	if err != nil || !e.ownsClaim(x) || !v.requestBound() || v.Requester != e.Controller || !e.canReserve(ctx, v.Candidate, v.Service) || !v.Invalidated || !v.Withdrawn || x.DeletionTimestamp != nil || releasing(x) || x.Annotations[termKey] != e.writer.term || !x.hasOnlyNATFinalizer() || string(x.UID) != v.ReservationUID {
		return nil
	}
	if v.matchesClaim(x) {
		if !claimConfirmed(x, "Invalidated") {
			return nil
		}
		if v.RenewID == "" {
			v.RenewID = fresh()
			if err = e.persist(ctx, r); err != nil {
				return err
			}
		}
		if !current() {
			return errSync
		}
		x.Spec.RequestID = v.RenewID
		if err := e.tryClaimUpdate(ctx, x); err != nil {
			return err
		}
		x, err = e.lookupClaim(ctx, v.Candidate)
	}
	spec := v.claimSpec()
	spec.RequestID = v.RenewID
	if err != nil || !e.ownsClaim(x) || releasing(x) || !x.hasOnlyNATFinalizer() || v.RenewID == "" || !spec.equal(x.Spec) || string(x.UID) != v.ReservationUID || !v.nextGeneration(x) {
		return nil
	}
	if !e.writer.check(ctx) {
		return errSync
	}
	v.renewed(x)
	return e.persist(ctx, r)
}

func (v *responsibility) renewed(x *VIPReservationClaim) {
	*v = responsibility{Candidate: v.Candidate, Generation: v.Generation, Policy: v.Policy, Service: v.Service, Requester: v.Requester, RequestGeneration: v.ReservationGeneration + 1, RequestID: v.RenewID, ReservationUID: v.ReservationUID, ReservationGeneration: x.Generation, Intent: "Reserve"}
}
