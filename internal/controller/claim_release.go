package controller

import (
	"context"
	"log/slog"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
		if renew != nil && !renew() {
			return errSync
		}
		var receiver *responsibility
		if shared && renew != nil && v.readyForRenewal() {
			receiver = e.renewalPeer(ctx, db, v)
			if receiver == nil {
				// Keep local demand while the peer is withdrawing or cannot
				// be verified. The marker alone never authorizes renewal.
				if v.WaitingRenewal {
					return nil
				}
				v.WaitingRenewal = true
				return e.persist(ctx, r)
			}
		}
		if shared && !e.fenceHandoff(ctx, db, r, v, receiver) {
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
			if v.Invalidated && !v.ModeChanged && !releasing(x) && x.DeletionTimestamp == nil && renew != nil {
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

// Prefer a waiting receiver. Two delayed journal writes may have elected
// both gateways, so break that tie consistently before fencing the handoff.
func (e *Engine) renewalPeer(ctx context.Context, db inventory, v *responsibility) *responsibility {
	for _, r := range db {
		for _, other := range r.Entries {
			if other != v && other.WaitingRenewal && other.readyForRenewal() &&
				sameReservationIdentity(v, other) && (!v.WaitingRenewal || other.Mapping.MappingID < v.Mapping.MappingID) &&
				e.receiverWanted(ctx, r, other) {
				return other
			}
		}
	}
	return nil
}

// A peer may have been deleted or reduced since its last management round.
// Check the live binding and exact demand before giving up the local one.
func (e *Engine) receiverWanted(ctx context.Context, r *record, v *responsibility) bool {
	var a api.NATMapping
	if e.Reader.Get(ctx, r.App, &a) != nil || !started(&a, r) || target(&a) != v.Service {
		return false
	}
	// The Service, gateway and policy may change independently of the app.
	// A new app generation may also retain this exact entry.
	var g api.NATGateway
	if e.Reader.Get(ctx, client.ObjectKey{Name: r.Gateway}, &g) != nil || string(g.UID) != r.GatewayUID || g.DeletionTimestamp != nil {
		return false
	}
	snap := e.Read(ctx)
	if !snap.Current {
		return false
	}
	q := e.resolve(ctx, &a, &g, snap.Policy)
	for _, choice := range q.Choices {
		for _, option := range choice.Options {
			if option.Owner == v.Owner && option.Mapping.MappingID == v.Mapping.MappingID && option.Reservation == "Cooperative" {
				return true
			}
		}
	}
	return false
}

// Invalidate a delayed removal from the receiving Secret before the
// outgoing Secret drops its reference. Same-Secret exits already share CAS.
func (e *Engine) fenceHandoff(ctx context.Context, db inventory, r *record, v, receiver *responsibility) bool {
	for _, other := range db {
		for _, ref := range other.Entries {
			if ref == v || receiver != nil && ref != receiver || !sameReservationIdentity(v, ref) {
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
