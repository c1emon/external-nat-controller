package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"strconv"
	"strings"
	"time"
)

func clearView(o gateway.Observation) bool {
	if !mapping.CompleteCoverage(o.Coverage) || !o.Protection.Complete || len(o.Risks) > 0 {
		return false
	}
	for _, d := range o.Mappings {
		if len(d.Deviations) > 0 {
			return false
		}
	}
	return true
}
func (v *responsibility) withdraw(o gateway.Observation, exclusive bool) {
	if v.Withdrawn {
		return
	}
	if v.Op == nil && v.Base == "" && v.Version == "" {
		if v.Cleaning && len(v.Risks) == 0 && !v.Creating {
			v.Withdrawn = true
		}
		return
	}
	if v.Op == nil || v.Op.Kind != "Delete" || !clearView(o) || gateway.Compare(v.Op.Expected, v.Base) < 0 || v.CreateOp != nil && gateway.Compare(v.Op.Expected, v.CreateOp.Expected) < 0 || !mapping.Withdrawn(v.Mapping, v.Op.Expected, o, exclusive) {
		return
	}
	v.Op.Pending = false
	if v.CreateOp != nil {
		v.CreateOp.Pending = false
	}
	v.Cleaning = true
	v.Withdrawn = true
	v.Risks = nil
	v.Deviations = nil
}
func (db inventory) handoff(v *responsibility) (shared, safe bool) {
	for _, r := range db {
		for _, other := range r.Entries {
			if other == v {
				continue
			}
			if other.Op != nil && other.Op.Pending || other.CreateOp != nil && other.CreateOp.Pending || other.Owner.GatewayUID != v.Owner.GatewayUID || len(other.Risks) > 0 || len(other.Deviations) > 0 {
				return false, false
			}
			if endpointName(other.Candidate) != endpointName(v.Candidate) {
				continue
			}
			if other.Creating || other.Reservation != v.Reservation || other.Owner.ServiceUID != v.Owner.ServiceUID || other.ReservationUID != v.ReservationUID || other.RequestID != v.RequestID {
				return false, false
			}
			shared = true
		}
	}
	return shared, true
}
func releaseID(x *api.VIPReservation) string {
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
	if !v.Withdrawn || v.Creating || len(v.Risks) > 0 || len(v.Deviations) > 0 || v.Op != nil && !clearView(o) {
		return nil
	}
	if len(o.Risks) > 0 {
		return nil
	}
	for _, d := range o.Mappings {
		if len(d.Deviations) > 0 || d.Mapping.MappingID == v.Mapping.MappingID {
			return nil
		}
	}
	shared, safe := db.handoff(v)
	if !safe || !e.sameRecords(ctx, db) {
		return nil
	}
	if !shared && v.Reservation == "Cooperative" {
		x, err := e.reservation(ctx, v.Candidate)
		if err == nil && x == nil && v.ReservationUID == "" && v.Op == nil {
			delete(r.Entries, v.Mapping.MappingID)
			return e.persist(ctx, r)
		}
		if err == nil && x != nil && string(x.UID) == v.ReservationUID && releasing(x) && releaseID(x) != "" && x.Annotations[termKey] != e.writer.term && e.writer.check(ctx) {
			x.Annotations[termKey] = e.writer.term
			return e.Writer.Update(ctx, x)
		}
		if err != nil || x == nil || string(x.UID) != v.ReservationUID || !protectedObject(x) || x.Annotations[termKey] != e.writer.term {
			return nil
		}
		if x.Spec.Intent == "Reserve" {
			if v.Invalidated && !releasing(x) && x.DeletionTimestamp == nil && (renew != nil && renew()) {
				return e.renew(ctx, r, v, renew)
			}
			if !v.matches(x) {
				return nil
			}
			if !releasing(x) {
				x.Annotations[releaseKey] = string(x.UID) + "/" + v.RequestID + "/" + fresh()
				if !e.writer.check(ctx) {
					return errSync
				}
				return e.Writer.Update(ctx, x)
			}
			id := releaseID(x)
			if id == "" || !e.sameRecords(ctx, db) || !e.writer.check(ctx) {
				return errSync
			}
			x.Spec.Intent = "Release"
			x.Spec.RequestID = api.Name(id)
			_ = e.Writer.Update(ctx, x)
			x, err = e.reservation(ctx, v.Candidate)
			if err != nil || x == nil {
				return errSync
			}
		}
		spec := v.spec()
		spec.Intent = "Release"
		spec.RequestID = api.Name(releaseID(x))
		if spec.RequestID == "" || spec != x.Spec || string(x.UID) != v.ReservationUID || x.Generation != v.ReservationGeneration+1 || !protectedObject(x) || !strings.HasPrefix(x.Annotations[releaseKey], v.ReservationUID+"/"+v.RequestID+"/") {
			return nil
		}
	}
	delete(r.Entries, v.Mapping.MappingID)
	return e.persist(ctx, r)
}

const releasedKey = "external-nat.clemon.icu/released"

func ack(x *api.VIPReservation) string {
	return string(x.UID) + "/" + string(x.Spec.RequestID) + "/" + strconv.FormatInt(x.Status.ObservedGeneration, 10)
}
func deletingConfirmed(x *api.VIPReservation) bool {
	return x.DeletionTimestamp != nil && x.Spec.Intent == "Release" && x.Status.Result == "Released" && x.Status.RequestID == string(x.Spec.RequestID) && x.Generation == x.Status.ObservedGeneration+1 && x.Annotations[releasedKey] == ack(x)
}
func (e *Engine) released(ctx context.Context, db inventory, name string) error {
	var list api.VIPReservationList
	if e.Reader.List(ctx, &list) != nil {
		return errSync
	}
next:
	for i := range list.Items {
		x := &list.Items[i]
		if x.Annotations[purpose] != name || !protectedObject(x) || releaseID(x) == "" || !confirmed(x, "Released") && !deletingConfirmed(x) {
			continue
		}
		for _, r := range db {
			for _, v := range r.Entries {
				if r.Gateway != name || v.Op != nil && v.Op.Pending || v.CreateOp != nil && v.CreateOp.Pending || endpointName(v.Candidate) == x.Name || len(v.Deviations) > 0 || len(v.Risks) > 0 {
					continue next
				}
			}
		}
		if !e.sameRecords(ctx, db) || !e.writer.check(ctx) {
			return errSync
		}
		if x.Annotations[termKey] != e.writer.term {
			x.Annotations[termKey] = e.writer.term
			return e.Writer.Update(ctx, x)
		}
		if x.DeletionTimestamp == nil {
			if x.Annotations[releasedKey] != ack(x) {
				x.Annotations[releasedKey] = ack(x)
				return e.Writer.Update(ctx, x)
			}
			return e.Writer.Delete(ctx, x, client.Preconditions{UID: &x.UID, ResourceVersion: &x.ResourceVersion})
		}
		return e.mark(ctx, x, false)
	}
	return nil
}
func (e *Engine) complete(ctx context.Context, a *api.NATMapping, db inventory) error {
	uid := string(a.UID)
	if a.DeletionTimestamp == nil || !protectedObject(a) || a.Status.StartedUID != uid {
		return nil
	}
	r := db[uid]
	at := stamp(a.DeletionTimestamp.Time)
	if r != nil {
		if len(r.Entries) > 0 || r.UID != a.Status.RecordUID {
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
			if e.Reader.Get(ctx, client.ObjectKeyFromObject(a), &got) != nil || string(got.UID) != uid || got.Status.CompletedUID != uid || got.Status.CompletedDeletion != at || got.Status.RecordUID != r.UID {
				return errSync
			}
		}
		return e.removeRecord(ctx, r)
	}
	if a.Status.CompletedUID != uid || a.Status.CompletedDeletion != at || a.Status.RecordUID == "" || !e.sameRecords(ctx, db) {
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
	if g.Status.PendingRound != "" || until(g.Status.AllUntil).After(time.Now()) || until(g.Status.WriteUntil).After(time.Now()) || !e.sameRecords(ctx, db) {
		return nil
	}
	return e.mark(ctx, g, false)
}
