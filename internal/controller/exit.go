package controller

import (
	"context"
	"log/slog"
	"strings"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func releaseID(x *VIPReservationClaim) string {
	parts := strings.Split(x.Annotations[releaseKey], "/")
	if len(parts) != 3 || parts[0] != string(x.UID) || parts[1] == "" || parts[2] == "" || parts[1] == parts[2] {
		return ""
	}
	if x.Spec.Intent == "Reserve" && parts[1] != string(x.Spec.RequestID) || x.Spec.Intent == "Release" && parts[2] != string(x.Spec.RequestID) {
		return ""
	}
	return parts[2]
}

func (e *Engine) handoff(ctx context.Context, db inventory, r *record, v *responsibility, o gateway.Observation, renew func() bool) error {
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
		if !e.watchReady() || !e.ClaimAccess || !e.claimReady(ctx, db) || v.Requester != e.Controller || !v.spec().validTarget() || v.Intent != "Reserve" {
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
		x, err := e.reservation(ctx, v.Candidate)
		if err == nil && x == nil && v.ReservationUID == "" && v.Op == nil {
			delete(r.Entries, v.Mapping.MappingID)
			return e.persist(ctx, r)
		}
		if err != nil || !e.owns(x) || string(x.UID) != v.ReservationUID || !protectedObject(x) || len(x.Finalizers) != 1 {
			return nil
		}
		if x.Spec.Intent == "Release" && !v.handedOff(x, r.Gateway) || x.Spec.Intent == "Reserve" && !v.matches(x) {
			return nil
		}
		if releasing(x) && releaseID(x) != "" && x.Annotations[termKey] != e.writer.term {
			x.Annotations[termKey] = e.writer.term
			return e.tryClaimUpdate(ctx, x)
		}
		if x.Annotations[termKey] != e.writer.term {
			return nil
		}
		if x.Spec.Intent == "Reserve" {
			if v.Invalidated && !releasing(x) && x.DeletionTimestamp == nil && (renew != nil && renew()) {
				return e.renew(ctx, r, v, renew)
			}

			if !releasing(x) {
				x.Annotations[purpose] = r.Gateway
				x.Annotations[releaseKey] = string(x.UID) + "/" + v.RequestID + "/" + fresh()
				return e.tryClaimUpdate(ctx, x)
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
			if err := e.tryClaimUpdate(ctx, x); err != nil {
				return err
			}
			x, err = e.reservation(ctx, v.Candidate)
			if err != nil || x == nil {
				return nil
			}
		}
		if !e.owns(x) || x.Annotations[termKey] != e.writer.term || !v.handedOff(x, r.Gateway) {
			return nil
		}
	}
	if !e.writer.check(ctx) || !e.sameRecords(ctx, db) {
		return errSync
	}
	delete(r.Entries, v.Mapping.MappingID)
	return e.persist(ctx, r)
}

func (v *responsibility) handedOff(x *VIPReservationClaim, gateway string) bool {
	spec := v.spec()
	spec.Intent = "Release"
	spec.RequestID = releaseID(x)
	return v.RequestGeneration > 0 && spec.RequestID != "" && spec.equal(x.Spec) && string(x.UID) == v.ReservationUID &&
		x.Annotations[purpose] == gateway && v.nextGeneration(x) && protectedObject(x) && len(x.Finalizers) == 1 &&
		strings.HasPrefix(x.Annotations[releaseKey], v.ReservationUID+"/"+v.RequestID+"/")
}

// Invalidate a delayed removal from the receiving Secret before the
// outgoing Secret drops its reference. Same-Secret exits already share CAS.
func (e *Engine) fenceHandoff(ctx context.Context, db inventory, r *record, v *responsibility) bool {
	for _, other := range db {
		for _, ref := range other.Entries {
			if ref == v || !sameProtection(v, ref) {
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

// A Release remains discoverable even after the business journal, gateway
// and finalizer are gone. Never infer success from missing metadata.
func (e *Engine) released(ctx context.Context, db inventory, name string) error {
	if !e.ClaimAccess {
		return nil
	}
	if !e.watchReady() || !e.claimReady(ctx, db) {
		return errSync
	}
	var list VIPReservationClaimList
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
		if !e.owns(x) || x.Spec.Intent != "Release" || releaseID(x) == "" {
			slog.Warn("Claim has no verifiable handoff or matching journal", "claim", x.Name)
			continue
		}
		if !confirmed(x, "Released") {
			continue
		}
		if err := e.finishClaim(ctx, db, x); err != nil {
			failure = err
		}
	}
	return failure
}

func (e *Engine) finishClaim(ctx context.Context, db inventory, original *VIPReservationClaim) error {
	for range 3 {
		var x VIPReservationClaim
		if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(original), &x); err != nil {
			return client.IgnoreNotFound(err)
		}
		if x.UID != original.UID || !e.owns(&x) || x.Generation != original.Generation || !original.Spec.equal(x.Spec) ||
			x.Annotations[releaseKey] != original.Annotations[releaseKey] || x.Annotations[purpose] != original.Annotations[purpose] ||
			!confirmed(&x, "Released") || len(x.Finalizers) > 0 && (len(x.Finalizers) != 1 || !protectedObject(&x)) {
			return nil
		}
		if e.EnforceClaims && e.Read(ctx).claimRequester != e.Controller || !e.claimReady(ctx, db) || !e.sameRecords(ctx, db) {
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
		if protectedObject(&x) {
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

func (e *Engine) complete(ctx context.Context, a *api.NATMapping, db inventory) error {
	uid := string(a.UID)
	if a.DeletionTimestamp == nil || !protectedObject(a) || a.Status.StartedUID != uid {
		return nil
	}
	r := db[uid]
	at := stamp(a.DeletionTimestamp.Time)
	if r != nil {
		if len(r.Entries) > 0 || r.binding() != a.Status.StartBinding {
			return nil
		}
		if r.Deletion == "" {
			r.Deletion = at
			if err := e.persist(ctx, r); err != nil {
				return err
			}
		}
		if r.Deletion != at {
			return errSync
		}
		if a.Status.CompletedUID == "" {
			a.Status.CompletedUID = uid
			a.Status.CompletedDeletion = at
			_ = e.Client.Status().Update(ctx, a)
			var got api.NATMapping
			if e.Reader.Get(ctx, client.ObjectKeyFromObject(a), &got) != nil || string(got.UID) != uid || got.Status.CompletedUID != uid || got.Status.CompletedDeletion != at || got.Status.StartBinding != r.binding() {
				return errSync
			}
		}
		return e.removeRecord(ctx, r)
	}
	if a.Status.CompletedUID != uid || a.Status.CompletedDeletion != at || a.Status.StartBinding == "" || !e.sameRecords(ctx, db) {
		return errSync
	}
	return e.mark(ctx, a, false)
}

func (e *Engine) finishGateway(ctx context.Context, g *api.NATGateway, db inventory) error {
	if g == nil || g.DeletionTimestamp == nil || !protectedObject(g) {
		return nil
	}
	for _, r := range db {
		if r.Gateway == g.Name && len(r.Entries) > 0 {
			return nil
		}
	}
	if locked(g.Status) || until(g.Status.AllUntil).After(time.Now()) || until(g.Status.WriteUntil).After(time.Now()) || !e.sameRecords(ctx, db) {
		return nil
	}
	return e.mark(ctx, g, false)
}
