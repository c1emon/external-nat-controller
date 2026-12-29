package controller

import (
	"context"
	"log/slog"

	"external-nat.clemon.icu/controller/internal/claim"
)

// One immutable read per endpoint for this scan only. Never use this
// observation to authorize device writes, renewal, release or deletion.
type claimObservation struct {
	claim             *claim.VIPReservationClaim
	takeoverAttempted bool
}

func (e *Engine) refreshClaims(ctx context.Context, db inventory) error {
	type request struct {
		uid, id    string
		generation int64
	}
	invalid := map[request]bool{}
	observations := map[string]*claimObservation{}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation != "Cooperative" {
				continue
			}
			name := endpointName(v.Candidate)
			obs := observations[name]
			if obs == nil {
				x, err := e.readClaim(ctx, name)
				obs = &claimObservation{claim: x}
				observations[name] = obs
				if err == nil && x == nil && v.Creating {
					slog.Warn("Claim creation unresolved; verify original request before recovery", "claim", name)
				}
			}
			if obs.claim != nil {
				if err := e.bindClaim(ctx, r, v, obs); err != nil {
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

func (e *Engine) bindClaim(ctx context.Context, r *record, v *responsibility, obs *claimObservation) error {
	x := obs.claim
	if !e.ownsClaim(x) || v.Requester != e.Controller || !onlyClaimFinalizer(x) || !e.claimReady(ctx, inventory{r.AppUID: r}) {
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
	if !obs.takeoverAttempted && e.watchReady() && x.Annotations[termKey] != e.writer.term {
		obs.takeoverAttempted = true
		next := x.DeepCopy()
		next.Annotations[termKey] = e.writer.term
		return e.tryClaimUpdate(ctx, next, "takeover")
	}
	return nil
}

// Re-read independently of the election. A delayed update can already
// have committed, in which case only exact renewal correlation may bind it.
func (e *Engine) renewClaim(ctx context.Context, r *record, v *responsibility, revalidate func() bool) error {
	x, err := e.lookupClaim(ctx, v.Candidate)
	if err != nil || !e.ownsClaim(x) || !v.readyForRenewal() || v.Requester != e.Controller ||
		!e.canReserve(ctx, v.Candidate, v.Service) || x.DeletionTimestamp != nil || releasing(x) ||
		x.Annotations[termKey] != e.writer.term || !onlyClaimFinalizer(x) || string(x.UID) != v.ReservationUID {
		return nil
	}
	if x.Spec.RequestID == v.RequestID {
		if v.lastClaimAction(x, r.Gateway, e.writer.term, carryRenewal) != renewReserve {
			return nil
		}
		if v.stageRenewal() {
			if err = e.persist(ctx, r); err != nil {
				return err
			}
		}
		if !e.admissionAllowed(ctx) || !revalidate() {
			return errSync
		}
		x.Spec.RequestID = v.RenewID
		if err := e.tryClaimUpdate(ctx, x, "renew"); err != nil {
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
