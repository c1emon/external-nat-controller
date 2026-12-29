package controller

import (
	"context"
	"log/slog"

	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/mapping"

	errors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const unstarted = "incus-lb.clemon.icu/unstarted"

func (e *Engine) lookupClaim(ctx context.Context, c mapping.Candidate) (*claim.VIPReservationClaim, error) {
	if !e.ClaimAccess {
		if c.Reservation == "Independent" {
			return nil, nil
		}
		return nil, errSync
	}
	if !e.watchReady() {
		return nil, errSync
	}
	return e.readClaim(ctx, endpointName(c))
}

// A failed watch must not hide a readable invalidation. Only refreshClaims may
// bypass the watch barrier, never admission, renewal or release.
func (e *Engine) readClaim(ctx context.Context, name string) (*claim.VIPReservationClaim, error) {
	if !e.ClaimAccess {
		return nil, errSync
	}
	var x claim.VIPReservationClaim
	err := e.Reader.Get(ctx, client.ObjectKey{Name: name}, &x)
	if errors.IsNotFound(err) {
		// A missing resource route can also be a 404.
		var list claim.VIPReservationClaimList
		if e.Reader.List(ctx, &list, client.MatchingFields{"metadata.name": name}) != nil || len(list.Items) != 0 {
			return nil, errSync
		}
		return nil, nil
	}
	if err != nil {
		return nil, errSync
	}
	return &x, nil
}

// A nil result only means the writer can continue. Never authorize an
// effect from this call. Require a fresh read of the requested change.
func (e *Engine) tryClaimUpdate(ctx context.Context, x *claim.VIPReservationClaim, operation string) error {
	if !e.writer.check(ctx) {
		return errSync
	}
	if err := e.Writer.Update(ctx, x.DeepCopy()); err != nil {
		slog.Warn("Claim update requires verification", "claim", x.Name, "operation", operation, "failure", claimFailure(err))
		if !e.writer.check(ctx) {
			return errSync
		}
	}
	return nil
}

// Do not expose admission messages or API response bodies.
func claimFailure(err error) string {
	switch {
	case errors.IsForbidden(err), errors.IsUnauthorized(err):
		return "access-denied"
	case errors.IsConflict(err):
		return "conflict"
	case errors.IsInvalid(err):
		return "invalid"
	case errors.IsNotFound(err):
		return "not-found"
	default:
		return "unavailable"
	}
}
