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
}

func (w *delayJournalUpdate) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if s, ok := obj.(*core.Secret); ok && client.ObjectKeyFromObject(s) == w.key {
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
	must(t, e.prepare(ctx, db, b, q, func() bool { return true }))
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
	err = claimSweepEngine(e, w).handoff(ctx, db, ra, ra.Entries[p.Mapping.MappingID], gateway.Observation{}, nil)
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
	must(t, e.handoff(ctx, db, rb, rb.Entries[q.Mapping.MappingID], gateway.Observation{}, nil))
	if err := e.Client.Update(ctx, w.pending); !apierrors.IsConflict(err) {
		t.Fatalf("API server must reject delayed A removal, got %v", err)
	}
	db, err = e.recover(ctx)
	must(t, err)
	ra = db[string(a.UID)]
	v := ra.Entries[p.Mapping.MappingID]
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if len(db[string(b.UID)].Entries) != 0 || v == nil || !v.matches(x) || releasing(x) {
		t.Fatal("A must remain responsible for the original Reserve")
	}
	for range 2 {
		must(t, e.handoff(ctx, db, ra, v, gateway.Observation{}, nil))
	}
	after, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if len(ra.Entries) != 0 || after == nil || after.UID != x.UID || !v.handedOff(after, g.Name) {
		t.Fatal("last reference did not hand off to Release")
	}
}
