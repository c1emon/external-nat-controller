package controller

import (
	"context"
	"log/slog"

	"external-nat.clemon.icu/controller/internal/claim"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A Release remains discoverable even after the business journal, gateway
// and finalizer are gone. Never infer success from missing metadata.
func (e *Engine) finalizeReleasedClaims(ctx context.Context, db inventory, name string) error {
	if !e.ClaimAccess {
		return nil
	}
	if !e.watchReady() || !e.claimReady(ctx, db) {
		return errSync
	}
	var list claim.VIPReservationClaimList
	if err := e.Reader.List(ctx, &list); err != nil {
		return err
	}
	var failure error
next:
	for i := range list.Items {
		x := &list.Items[i]
		if x.Spec.Requester != e.Controller || name != "" && x.Annotations[purpose] != name {
			continue
		}
		for _, r := range db {
			for _, v := range r.Entries {
				if endpointName(v.Candidate) == x.Name || affectsEndpoint(v, x.Name) {
					continue next
				}
			}
		}
		if !e.ownsClaim(x) || x.Spec.Intent != "Release" || releaseID(x) == "" {
			slog.Warn("Claim has no verifiable handoff or matching journal", "claim", x.Name)
			continue
		}
		if !claimConfirmed(x, "Released") {
			continue
		}
		if err := e.finishClaim(ctx, db, x); err != nil {
			failure = err
		}
	}
	return failure
}

func (e *Engine) finishClaim(ctx context.Context, db inventory, original *claim.VIPReservationClaim) error {
	for range 3 {
		var x claim.VIPReservationClaim
		if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(original), &x); err != nil {
			return client.IgnoreNotFound(err)
		}
		if x.UID != original.UID || !e.ownsClaim(&x) || x.Generation != original.Generation || !original.Spec.Equal(x.Spec) ||
			x.Annotations[releaseKey] != original.Annotations[releaseKey] || x.Annotations[purpose] != original.Annotations[purpose] ||
			!claimConfirmed(&x, "Released") || len(x.Finalizers) > 0 && !onlyClaimFinalizer(&x) {
			return nil
		}
		if e.Read(ctx).claimRequester != e.Controller || !e.claimReady(ctx, db) || !e.sameRecords(ctx, db) {
			return errSync
		}
		clear, err := e.gatewayRisksClear(ctx, endpointFilter(x.Name))
		if err != nil || !clear {
			return err
		}
		if !e.writer.check(ctx) {
			return errSync
		}
		if x.Annotations[termKey] != e.writer.term {
			x.Annotations[termKey] = e.writer.term
			if err := e.Writer.Update(ctx, &x); err != nil {
				return err
			}
			continue
		}
		if hasNATFinalizer(&x) {
			x.Finalizers = nil
			if err := e.Writer.Update(ctx, &x); err != nil {
				return err
			}
			if x.DeletionTimestamp != nil {
				return nil
			}
			continue
		}
		if x.DeletionTimestamp != nil {
			return nil
		}
		return client.IgnoreNotFound(e.Writer.Delete(ctx, &x, client.Preconditions{UID: &x.UID, ResourceVersion: &x.ResourceVersion}))
	}
	return errSync
}
