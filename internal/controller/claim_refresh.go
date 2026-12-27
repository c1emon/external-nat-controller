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
	if v.observeClaimIdentity(x, r.Gateway) {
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
	if err != nil || !e.ownsClaim(x) || !v.readyForRenewal() || v.Requester != e.Controller ||
		!e.canReserve(ctx, v.Candidate, v.Service) || x.DeletionTimestamp != nil || releasing(x) ||
		x.Annotations[termKey] != e.writer.term || !x.hasOnlyNATFinalizer() || string(x.UID) != v.ReservationUID {
		return nil
	}
	if v.matchesClaim(x) {
		if !claimConfirmed(x, "Invalidated") {
			return nil
		}
		if v.stageRenewal() {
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
	if err != nil || !e.ownsClaim(x) {
		return nil
	}
	if !e.writer.check(ctx) {
		return errSync
	}
	if !v.acceptRenewal(x) {
		return nil
	}
	return e.persist(ctx, r)
}
