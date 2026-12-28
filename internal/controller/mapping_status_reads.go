package controller

import (
	"context"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Scoped to one publication. These observations never enter a write,
// reservation handoff, or the evidence journal.
type statusReads struct {
	snap    Snapshot
	blocked map[string]bool
	claims  map[string]statusClaim
}

type statusClaim struct {
	claim *VIPReservationClaim
	err   error
}

func (s *statusReads) forget(c mapping.Candidate) {
	delete(s.claims, endpointName(c))
}

type reservationStatus struct {
	priorMode, reason string
	showReason        bool
}

func (s *statusReads) collect(ctx context.Context, e *Engine, r mapping.Request, plans []mapping.Plan, db inventory) map[string]reservationStatus {
	if unavailableReason(r) != "" {
		return nil
	}
	out := make(map[string]reservationStatus)
	rec := db[string(r.App.UID)]
	var modes map[string]string
	for _, p := range plans {
		id := p.Mapping.MappingID
		if _, _, ok := p.DecisionFor(r); !ok || id == "" || decisionOnly(p.Reason) {
			continue
		}
		var v *responsibility
		if rec != nil {
			v = rec.Entries[id]
		}
		if r.OverLimit && v == nil {
			continue
		}
		var fact reservationStatus
		if v != nil {
			fact.priorMode = v.Reservation
			// Device rejection and the LB's receipt for an already bound
			// shared Claim are independent facts.
			if !v.Cleaning && !v.Invalidated && (v.Rejection == "" || v.Reservation == "Cooperative" && v.ReservationUID != "") {
				fact.reason = s.existing(ctx, e, v)
				fact.showReason = fact.reason != "" && (v.Reservation == "Cooperative" || e.ClaimAccess && strings.HasPrefix(fact.reason, "Claim"))
			}
		} else {
			// Preparation mutates the inventory between requests. Never
			// carry this display-only index into a later collect or write.
			if modes == nil {
				modes = db.reservationModes()
			}
			fact.priorMode = modes[endpointName(p.Candidate)]
			if p.Action == mapping.Add && p.Reason != "Denied" && (fact.priorMode == "" || fact.priorMode == p.Reservation) {
				fact = s.addition(ctx, e, r, p, db)
			}
		}
		out[id] = fact
	}
	return out
}

func (s *statusReads) existing(ctx context.Context, e *Engine, v *responsibility) string {
	if s.blocked == nil {
		s.blocked = make(map[string]bool)
		// Include unpublished pending rounds. Unknown scope or a failed
		// list blocks every endpoint, just as for a live endpoint check.
		clear, err := e.gatewayRisksClear(ctx, func(g api.NATGatewayStatus) bool {
			for _, key := range g.UnsafeEndpoints {
				if !endpointKey.MatchString(key) {
					return true
				}
				s.blocked[key] = true
			}
			return false
		})
		s.blocked["*"] = err != nil || !clear
	}
	if s.blocked["*"] || s.blocked[endpointName(v.Candidate)] {
		return "Cleaning"
	}
	if !e.claimPolicyReady(s.snap) {
		return "ClaimUnavailable"
	}
	if reason := v.pendingClaimReason(); reason != "" {
		return reason
	}
	x, err := s.lookup(ctx, e, v.Candidate)
	if err != nil {
		return "ClaimUnavailable"
	}
	if v.Reservation != "Independent" && v.Version == "" && (!e.validRequester(v.Candidate, v.Service) || !s.snap.allowsReservation(e.Controller, v.Candidate, v.Service)) {
		return "ClaimOwnerUnknown"
	}
	return e.claimReason(v, x, false)
}

func (s *statusReads) addition(ctx context.Context, e *Engine, r mapping.Request, p mapping.Plan, db inventory) reservationStatus {
	switch p.Reservation {
	case "Cooperative":
		service := target(r.App)
		if !e.validRequester(p.Candidate, service) || !s.snap.allowsReservation(e.Controller, p.Candidate, service) {
			return reservationStatus{reason: "ClaimOwnerUnknown"}
		}
	case "Independent":
		if !e.ClaimAccess {
			return reservationStatus{}
		}
	default:
		return reservationStatus{}
	}
	x, err := s.lookup(ctx, e, p.Candidate)
	if err != nil {
		return reservationStatus{reason: "ClaimUnavailable"}
	}
	if x != nil {
		if p.Reservation == "Independent" && e.ownsClaim(x) {
			return reservationStatus{priorMode: "Cooperative"}
		}
		if ref, ok := db.share(p.Candidate); !ok || ref == nil || !e.ownsClaim(x) || !ref.matchesClaim(x) {
			return reservationStatus{reason: "ClaimConflict"}
		}
	}
	return reservationStatus{}
}

func (s *statusReads) lookup(ctx context.Context, e *Engine, c mapping.Candidate) (*VIPReservationClaim, error) {
	if !e.ClaimAccess {
		return e.lookupClaim(ctx, c)
	}
	if !e.watchReady() {
		return nil, errSync
	}
	if s.claims == nil {
		s.claims = make(map[string]statusClaim)
	}
	name := endpointName(c)
	if x, ok := s.claims[name]; ok {
		return x.claim, x.err
	}
	x, err := e.lookupClaim(ctx, c)
	s.claims[name] = statusClaim{x, err}
	return x, err
}
