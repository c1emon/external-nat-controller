package controller

import (
	"context"
	"log/slog"
	"strings"

	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/gateway"
)

type claimExitAction uint8

const (
	waitForClaim claimExitAction = iota
	recordWait
	handoffReference
	takeOverRelease
	renewReserve
	releaseReserve
	completeHandoff
)

// Use only during this handoff. The receiver and Claim carry the exact
// records whose versions will fence the selected action.
type claimExit struct {
	action   claimExitAction
	receiver *responsibility
	claim    *claim.VIPReservationClaim
}

func (e *Engine) decideClaimExit(ctx context.Context, db inventory, r *record, v *responsibility, peers []*responsibility, demand renewalDemand) claimExit {
	if demand == holdReference {
		return claimExit{}
	}
	if len(peers) > 0 {
		if demand == yieldReference {
			return claimExit{action: handoffReference, receiver: peers[0]}
		}
		for _, peer := range v.waitingReceivers(peers) {
			if e.receiverWanted(ctx, db[peer.Owner.MappingUID], peer) {
				return claimExit{action: handoffReference, receiver: peer}
			}
		}
		if v.WaitingRenewal {
			return claimExit{}
		}
		return claimExit{action: recordWait}
	}
	x, err := e.lookupClaim(ctx, v.Candidate)
	if err != nil || x != nil && !e.ownsClaim(x) {
		return claimExit{}
	}
	return claimExit{action: v.lastClaimAction(x, r.Gateway, e.writer.term, demand), claim: x}
}

// The last reference can disappear only after proving non-creation or
// observing the exact Release. A pending Release takes precedence over demand.
func (v *responsibility) lastClaimAction(x *claim.VIPReservationClaim, gateway, term string, demand renewalDemand) claimExitAction {
	if x == nil {
		if v.unboundReservation() && !v.Creating && demand == yieldReference {
			return completeHandoff
		}
		return waitForClaim
	}
	if !v.matchesClaim(x) && !v.handedOff(x, gateway) {
		return waitForClaim
	}
	if x.Annotations[termKey] != term {
		if releasing(x) && releaseID(x) != "" {
			return takeOverRelease
		}
		return waitForClaim
	}
	if x.Spec.Intent == "Release" {
		return completeHandoff
	}
	if releasing(x) || x.DeletionTimestamp != nil || demand == yieldReference {
		return releaseReserve
	}
	if demand == carryRenewal && v.readyForRenewal() && claimConfirmed(x, "Invalidated") {
		return renewReserve
	}
	return waitForClaim
}

func (v *responsibility) clearForHandoff(o gateway.Observation) bool {
	if !v.Withdrawn || v.Creating || v.risky() || v.Op != nil && (!clearView(o) || !v.pastWrites(o)) || len(o.Risks) > 0 {
		return false
	}
	for _, d := range o.Mappings {
		if unresolved(d.Deviations) || d.Mapping.MappingID == v.Mapping.MappingID {
			return false
		}
	}
	return true
}

func (e *Engine) handoffReservation(ctx context.Context, db inventory, r *record, v *responsibility, o gateway.Observation, demand renewalDemand, current func() bool) error {
	if demand == holdReference || !v.clearForHandoff(o) {
		return nil
	}
	peers, safe := db.handoff(v)
	if !safe || !e.sameRecords(ctx, db) || !e.endpointSafe(ctx, endpointName(v.Candidate)) {
		return nil
	}
	if v.Reservation == "Independent" {
		return e.dropReference(ctx, db, r, v)
	}
	if !e.watchReady() || !e.ClaimAccess || !e.claimReady(ctx, db) || v.Requester != e.Controller || !v.claimSpec().ValidTarget() || v.Intent != "Reserve" {
		return nil
	}
	if demand == carryRenewal && (!v.readyForRenewal() || current == nil || !current()) {
		return errSync
	}

	if len(peers) == 0 {
		if err := e.fenceJoins(ctx, db, v); err != nil {
			return err
		}
	}

	next := e.decideClaimExit(ctx, db, r, v, peers, demand)
	switch next.action {
	case recordWait:
		v.WaitingRenewal = true
		return e.persist(ctx, r)
	case handoffReference:
		if !e.fenceHandoff(ctx, db, r, next.receiver) {
			return errSync
		}
		return e.dropReference(ctx, db, r, v)
	case takeOverRelease:
		next.claim.Annotations[termKey] = e.writer.term
		return e.tryClaimUpdate(ctx, next.claim, "takeover")
	case renewReserve:
		return e.renewClaim(ctx, r, v, current)
	case releaseReserve:
		return e.releaseClaim(ctx, db, r, v, next.claim)
	case completeHandoff:
		return e.dropReference(ctx, db, r, v)
	default:
		return nil
	}
}

// A receiving journal might still have an in-flight addition. Cancel it
// before the last reference reads the Claim for either renewal or release.
func (e *Engine) fenceJoins(ctx context.Context, db inventory, v *responsibility) error {
	prefix := endpointName(v.Candidate) + "/"
	for _, receiver := range db {
		if strings.HasPrefix(receiver.Join, prefix) {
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
	return nil
}

func (e *Engine) releaseClaim(ctx context.Context, db inventory, r *record, v *responsibility, x *claim.VIPReservationClaim) error {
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
	got, err := e.lookupClaim(ctx, v.Candidate)
	if err != nil || !e.ownsClaim(got) || got.Annotations[termKey] != e.writer.term || !v.handedOff(got, r.Gateway) {
		return nil
	}
	return e.dropReference(ctx, db, r, v)
}

func (e *Engine) dropReference(ctx context.Context, db inventory, r *record, v *responsibility) error {
	if !e.writer.check(ctx) || !e.sameRecords(ctx, db) {
		return errSync
	}
	delete(r.Entries, v.Mapping.MappingID)
	return e.persist(ctx, r)
}

// Invalidate a delayed removal from exactly the receiving Secret before
// dropping the outgoing reference. Same-Secret exits already share CAS.
func (e *Engine) fenceHandoff(ctx context.Context, db inventory, r *record, receiver *responsibility) bool {
	other := db[receiver.Owner.MappingUID]
	if other == nil || other.Entries[receiver.Mapping.MappingID] != receiver {
		return false
	}
	if other == r {
		return true
	}
	if !e.writer.check(ctx) {
		return false
	}
	receiver.Handoff = fresh()
	return e.persist(ctx, other) == nil && e.sameRecords(ctx, db)
}
