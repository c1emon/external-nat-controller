//go:build integration

package controller

import (
	"context"
	"errors"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type delayJournalUpdate struct {
	client.Writer
	key     client.ObjectKey
	pending *core.Secret
	skip    int
}

func (w *delayJournalUpdate) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if s, ok := obj.(*core.Secret); ok && client.ObjectKeyFromObject(s) == w.key {
		if w.skip > 0 {
			w.skip--
			return w.Writer.Update(ctx, obj, opts...)
		}
		w.pending = s.DeepCopy()
		return context.DeadlineExceeded
	}
	return w.Writer.Update(ctx, obj, opts...)
}

func TestClaimHandoffFencesDelayedRemoval(t *testing.T) {
	ctx := t.Context()
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	b := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "second", Namespace: a.Namespace}, Spec: a.Spec}
	must(t, e.Client.Create(ctx, b))
	must(t, e.start(ctx, b, g, db, 1))
	q := p
	q.Owner.MappingUID = string(b.UID)
	q.Mapping.ExternalPort++
	var err error
	q.Mapping, err = mapping.Identify(q.Owner, q.Mapping)
	must(t, err)
	must(t, e.prepareReservation(ctx, db, b, q, func() bool { return true }))
	for _, plan := range []mapping.Plan{p, q} {
		r := db[plan.Owner.MappingUID]
		v := r.Entries[plan.Mapping.MappingID]
		if v == nil || v.ReservationUID == "" {
			t.Fatal("unbound shared reservation")
		}
		v.Cleaning = true
		v.withdraw(gateway.Observation{}, true)
		must(t, e.persist(ctx, r))
	}

	// A delegates to B. Hold the actual outgoing A update past its timeout.
	ra := db[string(a.UID)]
	w := &delayJournalUpdate{Writer: e.Writer, key: client.ObjectKeyFromObject(ra.secret)}
	err = withTestWriter(e, w).handoffReservation(ctx, db, ra, ra.Entries[p.Mapping.MappingID], gateway.Observation{}, yieldReference, nil)
	if !errors.Is(err, errSync) || w.pending == nil {
		t.Fatal("missing delayed A update")
	}
	pending, err := decode(w.pending)
	must(t, err)
	if len(pending.Entries) != 0 {
		t.Fatal("delayed update did not remove A")
	}

	// Both entries still exist. B now hands back to A and exits first.
	db, err = e.recover(ctx)
	must(t, err)
	rb := db[string(b.UID)]
	must(t, e.handoffReservation(ctx, db, rb, rb.Entries[q.Mapping.MappingID], gateway.Observation{}, yieldReference, nil))
	if err := e.Client.Update(ctx, w.pending); !apierrors.IsConflict(err) {
		t.Fatalf("API server must reject delayed A removal, got %v", err)
	}
	db, err = e.recover(ctx)
	must(t, err)
	ra = db[string(a.UID)]
	v := ra.Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if len(db[string(b.UID)].Entries) != 0 || v == nil || !v.matchesClaim(x) || releasing(x) {
		t.Fatal("A must remain responsible for the original Reserve")
	}
	for range 2 {
		must(t, e.handoffReservation(ctx, db, ra, v, gateway.Observation{}, yieldReference, nil))
	}
	after, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if len(ra.Entries) != 0 || after == nil || after.UID != x.UID || !v.handedOff(after, g.Name) {
		t.Fatal("last reference did not hand off to Release")
	}
}

func TestClaimHandoffFencesDelayedAddition(t *testing.T) {
	for skip, stage := range []string{"preparation", "reference"} {
		t.Run(stage, func(t *testing.T) {
			e, g, a, db, p, _ := fixture(t, "Cooperative")
			ctx := t.Context()
			h := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "other"}, Spec: g.Spec}
			h.Spec.Host = "other.invalid"
			must(t, e.Client.Create(ctx, h))
			must(t, e.mark(ctx, h, true))
			identity(h)
			must(t, e.Client.Status().Update(ctx, h))
			b := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "second", Namespace: a.Namespace}, Spec: a.Spec}
			b.Spec.Gateway = api.Name(h.Name)
			must(t, e.Client.Create(ctx, b))
			must(t, e.start(ctx, b, h, db, 2))

			q := p
			q.Owner.MappingUID, q.Owner.GatewayUID, q.Owner.GroupID = string(b.UID), string(h.UID), h.Status.ExternalIPGroups[0].GroupID
			q.Mapping.ExternalPort++
			var err error
			q.Mapping, err = mapping.Identify(q.Owner, q.Mapping)
			must(t, err)
			w := &delayJournalUpdate{skip: skip, Writer: e.Writer, key: client.ObjectKeyFromObject(db[string(b.UID)].secret)}
			if withTestWriter(e, w).prepareReservation(ctx, db, b, q, func() bool { return true }) == nil || w.pending == nil {
				t.Fatal("no delay")
			}
			pending, err := decode(w.pending)
			must(t, err)
			if len(pending.Entries) != skip || (pending.Join != "") != (skip == 0) {
				t.Fatal("unexpected stage of shared journal write")
			}
			db, err = e.recover(ctx)
			must(t, err)
			r := db[string(a.UID)]
			v := r.Entries[p.Mapping.MappingID]
			v.Cleaning = true
			v.withdraw(gateway.Observation{}, true)
			must(t, e.persist(ctx, r))
			must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
			if skip == 0 {
				// A late preparation can land but has no reference or dispatch authority.
				must(t, e.Client.Update(ctx, w.pending))
			} else if err := e.Client.Update(ctx, w.pending); !apierrors.IsConflict(err) {
				t.Fatalf("late addition was not fenced: %v", err)
			}
			db, err = e.recover(ctx)
			must(t, err)
			r = db[string(a.UID)]
			must(t, e.handoffReservation(ctx, db, r, r.Entries[p.Mapping.MappingID], gateway.Observation{}, yieldReference, nil))
			x, err := e.lookupClaim(ctx, p.Candidate)
			must(t, err)
			if len(r.Entries) != 0 || len(db[string(b.UID)].Entries) != 0 || x == nil || !v.handedOff(x, g.Name) {
				t.Fatal("original gateway did not finish release")
			}
		})
	}
}
