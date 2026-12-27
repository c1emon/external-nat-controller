package controller

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func endpointName(c mapping.Candidate) string {
	m := c.Mapping
	b := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", m.TargetAddress, m.Protocol, m.TargetPort)))
	return fmt.Sprintf(claimPrefix+"%x", b[:28])
}

func (v *responsibility) spec() VIPReservationClaimSpec {
	return VIPReservationClaimSpec{ServiceRef: &ClaimReference{Name: v.Service.Name, Namespace: v.Service.Namespace, UID: v.Owner.ServiceUID}, Requester: v.Requester, RequireAllocated: true, ReleasePolicy: "Explicit", LoadBalancerClass: v.Owner.Class, VIP: v.Mapping.TargetAddress, Protocol: v.Mapping.Protocol, ServicePort: int32(v.Mapping.TargetPort), RequestID: v.RequestID, Intent: v.Intent}
}

func confirmed(x *VIPReservationClaim, result string) bool {
	return x.UID != "" && x.Generation > 0 && x.Status.ObservedGeneration == x.Generation && x.Status.RequestID == string(x.Spec.RequestID) && x.Status.RequestID != "" && x.Status.Result == result && (result == "Released" && x.Spec.Intent == "Release" || result != "Released" && x.Spec.Intent == "Reserve")
}

func (v *responsibility) matches(x *VIPReservationClaim) bool {
	return protectedObject(x) && v.ReservationUID == string(x.UID) && v.ReservationUID != "" && x.Name == endpointName(v.Candidate) && v.ReservationGeneration == x.Generation && v.spec().equal(x.Spec)
}

func (e *Engine) reservation(ctx context.Context, c mapping.Candidate) (*VIPReservationClaim, error) {
	if !e.ClaimAccess {
		if c.Reservation == "Independent" {
			return nil, nil
		}
		return nil, errSync
	}
	if !e.watchReady() {
		return nil, errSync
	}
	var x VIPReservationClaim
	err := e.Reader.Get(ctx, client.ObjectKey{Name: endpointName(c)}, &x)
	if errors.IsNotFound(err) {
		// A missing resource route can also be a 404.
		var list VIPReservationClaimList
		if e.Reader.List(ctx, &list, client.MatchingFields{"metadata.name": endpointName(c)}) != nil || len(list.Items) != 0 {
			return nil, errSync
		}
		return nil, nil
	}
	if err != nil {
		return nil, errSync
	}
	return &x, nil
}

// Called under the single writer's serialization. Never wait for LB status.
func (e *Engine) prepare(ctx context.Context, db inventory, a *api.NATMapping, p mapping.Plan, current func() bool) error {
	r := db[p.Owner.MappingUID]
	ref, ok := db.share(p.Candidate)
	if !ok || !e.claimReady(ctx, db) || !started(a, r) || !current() || !e.endpointSafe(ctx, endpointName(p.Candidate)) {
		return nil
	}
	id := p.Mapping.MappingID
	v := r.Entries[id]
	x, err := e.reservation(ctx, p.Candidate)
	if err != nil {
		return err
	}
	if v == nil {
		v = &responsibility{Candidate: p.Candidate, Generation: a.Generation, Policy: p.PolicyVersion, Service: target(a)}
		if p.Reservation == "Cooperative" {
			v.Requester = e.Controller
			v.Intent = "Reserve"
			v.RequestID = fresh()
			if ref != nil {
				if x == nil || !ref.matches(x) || x.DeletionTimestamp != nil || releasing(x) || x.Annotations[termKey] != e.writer.term {
					return nil
				}
				v.RequestGeneration = ref.RequestGeneration
				v.RequestID = ref.RequestID
				v.ReservationUID = ref.ReservationUID
				v.ReservationGeneration = ref.ReservationGeneration
			} else if x != nil {
				return nil
			}
		} else if x != nil {
			return nil
		}
		r.Entries[id] = v
		if !fits(a, r, 0) {
			delete(r.Entries, id)
			return errSync
		}
		if err = e.persist(ctx, r); err != nil {
			return err
		}
	}
	if v.Reservation == "Independent" {
		return nil
	}
	if x == nil {
		if v.Creating || v.ReservationUID != "" || v.RetryAfter.After(time.Now()) || !current() {
			return nil
		}
		v.Creating = true
		if err = e.persist(ctx, r); err != nil {
			return err
		}
		if !current() || !e.writer.check(ctx) {
			v.Creating = false
			return e.persist(ctx, r)
		}
		obj := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(p.Candidate), Finalizers: []string{finalizer}, Annotations: map[string]string{unstarted: "v1", termKey: e.writer.term, purpose: r.Gateway}}, Spec: v.spec()}
		createErr := e.Writer.Create(ctx, obj)
		if errors.IsForbidden(createErr) || errors.IsInvalid(createErr) {
			// A definitive admission rejection rules out a delayed create.
			v.Creating = false
			v.RetryAfter = time.Now().UTC().Add(30 * time.Second)
			return e.persist(ctx, r)
		}
		x, err = e.reservation(ctx, p.Candidate)
		if err != nil || x == nil {
			return errSync
		}
	}
	return e.bind(ctx, r, v, x)
}

// Only for correlating our exact spec update. A concurrent deletion can
// advance generation once more. LB status still requires the exact generation.
func (v *responsibility) nextGeneration(x *VIPReservationClaim) bool {
	return x.Generation == v.ReservationGeneration+1 ||
		x.DeletionTimestamp != nil && x.Generation == v.ReservationGeneration+2
}

func (e *Engine) bind(ctx context.Context, r *record, v *responsibility, x *VIPReservationClaim) error {
	if v.RenewID != "" && v.Withdrawn && v.Invalidated && protectedObject(x) && string(x.UID) == v.ReservationUID && v.nextGeneration(x) {
		spec := v.spec()
		spec.RequestID = v.RenewID
		if spec.equal(x.Spec) {
			v.renewed(x)
			if err := e.persist(ctx, r); err != nil {
				return err
			}
		}
	}
	if v.Creating && v.spec().equal(x.Spec) && protectedObject(x) && x.UID != "" && (x.Generation == 1 || x.Generation == 2 && x.DeletionTimestamp != nil) && x.Annotations[purpose] == r.Gateway {
		v.ReservationUID = string(x.UID)
		v.ReservationGeneration = x.Generation
		v.Creating = false
		v.RequestGeneration = 1
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if x.DeletionTimestamp != nil && v.ReservationGeneration+1 == x.Generation && v.ReservationUID == string(x.UID) && v.spec().equal(x.Spec) {
		v.ReservationGeneration = x.Generation
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if !v.matches(x) {
		return nil
	}
	if confirmed(x, "Invalidated") && !v.Invalidated {
		v.invalidateReservation()
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if x.Annotations[termKey] != e.writer.term && x.Annotations[termKey] != "" && e.writer.check(ctx) {
		x.Annotations[termKey] = e.writer.term
		return e.Writer.Update(ctx, x)
	}
	return nil
}

func (e *Engine) protected(ctx context.Context, v *responsibility) bool {
	return e.protection(ctx, v, true)
}

func (e *Engine) protection(ctx context.Context, v *responsibility, write bool) bool {
	if !e.claimReady(ctx, nil) || v.Cleaning || v.Creating || v.Invalidated || !e.endpointSafe(ctx, endpointName(v.Candidate)) {
		return false
	}
	x, err := e.reservation(ctx, v.Candidate)
	if err != nil {
		return false
	}
	if v.Reservation == "Independent" {
		return x == nil
	}
	return x != nil && (x.DeletionTimestamp == nil || !write && v.Version != "") && x.Annotations[termKey] == e.writer.term && !releasing(x) && v.matches(x) && confirmed(x, "Reserved")
}

func releasing(x *VIPReservationClaim) bool { _, ok := x.Annotations[releaseKey]; return ok }
func (e *Engine) refresh(ctx context.Context, db inventory) error {
	invalid := map[[2]string]bool{}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation != "Cooperative" {
				continue
			}
			x, err := e.reservation(ctx, v.Candidate)
			if x != nil && err == nil {
				if err = e.bind(ctx, r, v, x); err != nil {
					return err
				}
			}
			if v.Invalidated {
				invalid[[2]string{v.ReservationUID, v.RequestID}] = true
			}
		}
	}
	for _, r := range db {
		changed := false
		for _, v := range r.Entries {
			if invalid[[2]string{v.ReservationUID, v.RequestID}] && !v.Invalidated {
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

// After all dependencies are marked and the last original entry is
// withdrawn, renew a still wanted endpoint without inheriting its status.
func (e *Engine) renew(ctx context.Context, r *record, v *responsibility, current func() bool) error {
	x, err := e.reservation(ctx, v.Candidate)
	if err != nil || x == nil || !v.Invalidated || !v.Withdrawn || x.DeletionTimestamp != nil || releasing(x) || x.Annotations[termKey] != e.writer.term || !protectedObject(x) || string(x.UID) != v.ReservationUID {
		return errSync
	}
	if v.matches(x) {
		if v.RenewID == "" {
			v.RenewID = fresh()
			if err = e.persist(ctx, r); err != nil {
				return err
			}
		}
		if !current() || !e.writer.check(ctx) {
			return errSync
		}
		x.Spec.RequestID = v.RenewID
		_ = e.Writer.Update(ctx, x)
		x, err = e.reservation(ctx, v.Candidate)
	}
	spec := v.spec()
	spec.RequestID = v.RenewID
	if err != nil || x == nil || v.RenewID == "" || !spec.equal(x.Spec) || string(x.UID) != v.ReservationUID || !protectedObject(x) || !v.nextGeneration(x) {
		return errSync
	}
	v.renewed(x)
	return e.persist(ctx, r)
}

func (v *responsibility) renewed(x *VIPReservationClaim) {
	*v = responsibility{Candidate: v.Candidate, Generation: v.Generation, Policy: v.Policy, Service: v.Service, Requester: v.Requester, RequestGeneration: v.ReservationGeneration + 1, RequestID: v.RenewID, ReservationUID: v.ReservationUID, ReservationGeneration: x.Generation, Intent: "Reserve"}
}
