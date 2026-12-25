//go:build integration

package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"testing"
)

func TestRelease(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	must(t, e.Client.Delete(ctx, a))
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a))
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	for range 2 {
		must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	}
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if len(r.Entries) > 0 || x == nil || x.Spec.Intent != "Release" || x.Spec.RequestID == api.Name(v.RequestID) {
		t.Fatal("handoff")
	}
	must(t, e.complete(ctx, a, db))
	db, err = e.recover(ctx)
	must(t, err)
	must(t, e.complete(ctx, a, db))
	must(t, e.released(ctx, db, "edge"))
	x.Status = api.VIPReservationStatus{ObservedGeneration: x.Generation, RequestID: string(x.Spec.RequestID), Result: "Released"}
	must(t, e.Client.Status().Update(ctx, x))
	for range 3 {
		must(t, e.released(ctx, db, "edge"))
	}
	x, err = e.reservation(ctx, p.Candidate)
	if err != nil || x != nil {
		if x == nil {
			t.Fatal(err)
		}
		t.Fatal("retained", x.Generation, x.Status.ObservedGeneration, protectedObject(x), x.DeletionTimestamp != nil, confirmed(x, "Released"), releaseID(x) != "")
	}
}
