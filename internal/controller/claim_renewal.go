package controller

import (
	"context"
	"slices"
	"strings"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Demand describes this reference's role, never authority for an API write.
type renewalDemand uint8

const (
	holdReference  renewalDemand = iota // selection unresolved
	yieldReference                      // withdrawn or covered by another local reference
	carryRenewal                        // elected for this endpoint on this gateway
)

// Without management observations we can only cancel work that never reached
// the device. A surviving invalidated entry needs an online election.
func (v *responsibility) canExitOffline(in mapping.Input, q mapping.Request) bool {
	// Ignore Cleaning here. Invalidation alone sets that bit even when
	// the original Service and declaration still need a renewal.
	return v.Reservation == "Cooperative" && v.Withdrawn && v.Cleaning && v.Base == "" && v.Version == "" &&
		v.Op == nil && v.CreateOp == nil && v.Review == nil && !v.risky() && !v.Creating &&
		(!v.Invalidated || v.ModeChanged || in.Invalid(q, mapping.Prior{Candidate: v.Candidate}))
}

// Recompute selection after withdrawal. Selected survives a freeze even
// when no device write is currently allowed.
func (c *cycle) renewalReceivers(f mapping.Facts) map[string]*responsibility {
	receivers := map[string]*responsibility{}
	if !c.snap.Current {
		return receivers
	}
	in := c.input
	in.Old, in.Facts, in.Now = c.db.Prior(c.batch.Name), f, time.Now()
	plans, requests := in.PlanRequests(c.requestFits)
	for _, p := range plans {
		if !p.Selected || p.Reservation != "Cooperative" {
			continue
		}
		r := c.db[p.Owner.MappingUID]
		q := requests[p.Owner.MappingUID]
		if q.App == nil || !started(q.App, r) || r.Gateway != c.batch.Name {
			continue
		}
		v := r.Entries[p.Mapping.MappingID]
		if v == nil || v.Owner != p.Owner || v.Service != target(q.App) || !v.readyForRenewal() {
			continue
		}
		key := endpointName(v.Candidate)
		if prev := receivers[key]; prev == nil || v.Mapping.MappingID < prev.Mapping.MappingID {
			receivers[key] = v
		}
	}
	return receivers
}

func (c *cycle) renewalDemand(ctx context.Context, r *record, v *responsibility, f mapping.Facts, receivers map[string]*responsibility) renewalDemand {
	if !v.Invalidated || v.ModeChanged {
		return yieldReference
	}
	if receiver := receivers[endpointName(v.Candidate)]; receiver != nil {
		if receiver == v {
			return carryRenewal
		}
		return yieldReference
	}

	// A cleaning peer or missing checks can prevent selection even when
	// the declaration still covers this entry. Ignore our own Cleaning bit.
	q := c.request(r.AppUID)
	if q.App == nil || !started(q.App, r) || target(q.App) != v.Service ||
		c.snap.Policy != nil && c.snap.Policy.ReservationMode(v.Owner.Class) != "Cooperative" ||
		c.input.Invalid(q, mapping.Prior{Candidate: v.Candidate}) || f.Decisions[v.Mapping.MappingID] == "Deny" {
		return yieldReference
	}
	x, err := c.lookupClaim(ctx, v.Candidate)
	if err != nil || x == nil || x.DeletionTimestamp == nil && x.Spec.Intent == "Reserve" && !releasing(x) {
		return holdReference
	}
	return yieldReference
}

// Only same-identity peers from inventory.handoff participate. Prefer a
// durable waiter. Delayed writes may have made several gateways wait.
func (v *responsibility) waitingReceivers(peers []*responsibility) []*responsibility {
	var candidates []*responsibility
	for _, peer := range peers {
		if peer.WaitingRenewal && peer.readyForRenewal() && (!v.WaitingRenewal || peer.Mapping.MappingID < v.Mapping.MappingID) {
			candidates = append(candidates, peer)
		}
	}
	slices.SortFunc(candidates, func(a, b *responsibility) int {
		return strings.Compare(a.Mapping.MappingID, b.Mapping.MappingID)
	})
	return candidates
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
