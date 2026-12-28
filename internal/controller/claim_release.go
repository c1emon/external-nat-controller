package controller

import (
	"context"
	"log/slog"
	"strings"

	"external-nat.clemon.icu/controller/internal/gateway"
)

func (e *Engine) handoffReservation(ctx context.Context, db inventory, r *record, v *responsibility, o gateway.Observation, renew func() bool) error {
	if !v.Withdrawn || v.Creating || v.risky() || v.Op != nil && !clearView(o) {
		return nil
	}
	if len(o.Risks) > 0 {
		return nil
	}
	for _, d := range o.Mappings {
		if unresolved(d.Deviations) || d.Mapping.MappingID == v.Mapping.MappingID {
			return nil
		}
	}
	shared, safe := db.handoff(v)
	if !safe || !e.sameRecords(ctx, db) || !e.endpointSafe(ctx, endpointName(v.Candidate)) {
		return nil
	}
	if v.Reservation == "Cooperative" {
		if !e.watchReady() || !e.ClaimAccess || !e.claimReady(ctx, db) || v.Requester != e.Controller || !v.claimSpec().validTarget() || v.Intent != "Reserve" {
			return nil
		}
		if shared && !e.fenceHandoff(ctx, db, r, v) {
			return errSync
		}
	}
	if !shared && v.Reservation == "Cooperative" {
		// A receiving journal might still have an in-flight addition.
		// Cancel it before marking Release or changing the Reserve ID.
		for _, receiver := range db {
			if strings.HasPrefix(receiver.Join, endpointName(v.Candidate)+"/") {
				if !e.writer.check(ctx) {
					return errSync
				}
				receiver.Join = ""
				if err := e.persist(ctx, receiver); err != nil {
					return err
				}
			}
		}
		if !e.sameRecords(ctx, db) {
			return errSync
		}
		x, err := e.lookupClaim(ctx, v.Candidate)
		if err == nil && x == nil && v.unboundReservation() {
			delete(r.Entries, v.Mapping.MappingID)
			return e.persist(ctx, r)
		}
		if err != nil || !e.ownsClaim(x) || string(x.UID) != v.ReservationUID || !x.hasOnlyNATFinalizer() {
			return nil
		}
		if x.Spec.Intent == "Release" && !v.handedOff(x, r.Gateway) || x.Spec.Intent == "Reserve" && !v.matchesClaim(x) {
			return nil
		}
		if releasing(x) && releaseID(x) != "" && x.Annotations[termKey] != e.writer.term {
			x.Annotations[termKey] = e.writer.term
			return e.tryClaimUpdate(ctx, x, "takeover")
		}
		if x.Annotations[termKey] != e.writer.term {
			return nil
		}
		if x.Spec.Intent == "Reserve" {
			if v.Invalidated && !v.ModeChanged && !releasing(x) && x.DeletionTimestamp == nil && (renew != nil && renew()) {
				return e.renewClaim(ctx, r, v, renew)
			}

			if !releasing(x) {
				x.Annotations[purpose] = r.Gateway
				x.Annotations[releaseKey] = string(x.UID) + "/" + v.RequestID + "/" + fresh()
				return e.tryClaimUpdate(ctx, x, "mark-release")
			}
			id := releaseID(x)
			if id == "" || x.Annotations[purpose] != r.Gateway {
				slog.Warn("Invalid Claim release marker; retaining journal", "claim", x.Name)
				return nil
			}
			if !e.sameRecords(ctx, db) {
				return errSync
			}
			x.Spec.Intent = "Release"
			x.Spec.RequestID = id
			if err := e.tryClaimUpdate(ctx, x, "release"); err != nil {
				return err
			}
			x, err = e.lookupClaim(ctx, v.Candidate)
			if err != nil || x == nil {
				return nil
			}
		}
		if !e.ownsClaim(x) || x.Annotations[termKey] != e.writer.term || !v.handedOff(x, r.Gateway) {
			return nil
		}
	}
	if !e.writer.check(ctx) || !e.sameRecords(ctx, db) {
		return errSync
	}
	delete(r.Entries, v.Mapping.MappingID)
	return e.persist(ctx, r)
}

// Invalidate a delayed removal from the receiving Secret before the
// outgoing Secret drops its reference. Same-Secret exits already share CAS.
func (e *Engine) fenceHandoff(ctx context.Context, db inventory, r *record, v *responsibility) bool {
	for _, other := range db {
		for _, ref := range other.Entries {
			if ref == v || !sameReservationIdentity(v, ref) {
				continue
			}
			if other == r {
				return true
			}
			if !e.writer.check(ctx) {
				return false
			}
			ref.Handoff = fresh()
			return e.persist(ctx, other) == nil && e.sameRecords(ctx, db)
		}
	}
	return false
}
