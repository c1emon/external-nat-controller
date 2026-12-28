//go:build integration

package controller

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Exercise same-Secret and cross-Secret handoff in one local control plane.
// These entries never reach device dispatch and need no simulated PF state.
func TestMultipleEntriesClaimHandoff(t *testing.T) {
	ctx := t.Context()
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	b := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "peer", Namespace: a.Namespace}, Spec: a.Spec}
	port := intstr.FromInt(9443)
	b.Spec.Mappings = []api.MappingGroup{{ExternalPorts: &port}}
	must(t, e.Client.Create(ctx, b))
	must(t, e.start(ctx, b, g, db, 1))
	claim, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if claim == nil || claim.UID == "" {
		t.Fatal("missing original Claim")
	}
	claim.Status = VIPReservationClaimStatus{RequestID: claim.Spec.RequestID, ObservedGeneration: claim.Generation, Result: "Reserved"}
	must(t, fixtureAdmin(e).Status().Update(ctx, claim))
	join := func(app *api.NATMapping, address string, external uint16) mapping.Plan {
		t.Helper()
		q := p
		q.Owner.MappingUID = string(app.UID)
		q.Mapping.ExternalAddress, q.Mapping.ExternalPort = address, external
		var err error
		q.Mapping, err = mapping.Identify(q.Owner, q.Mapping)
		must(t, err)
		must(t, e.prepareReservation(ctx, db, app, q, func() bool { return true }))
		return q
	}
	same := join(a, "203.0.113.11", 8443)
	peer := join(b, "203.0.113.10", 9443)
	reload := func() {
		t.Helper()
		var err error
		db, err = e.recover(ctx)
		must(t, err)
	}
	reload()
	for _, q := range []mapping.Plan{p, same, peer} {
		v := db[q.Owner.MappingUID].Entries[q.Mapping.MappingID]
		if v == nil || !v.matchesClaim(claim) || !e.canUseReservation(ctx, v) {
			t.Fatal("consumer lost the original Reserve")
		}
	}
	for i, q := range []mapping.Plan{same, p, peer} {
		r := db[q.Owner.MappingUID]
		v := r.Entries[q.Mapping.MappingID]
		v.Cleaning = true
		v.withdraw(gateway.Observation{}, true)
		must(t, e.persist(ctx, r))
		for attempt := 0; attempt < 2 && r.Entries[q.Mapping.MappingID] != nil; attempt++ {
			must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, nil))
		}
		reload()
		if db[q.Owner.MappingUID].Entries[q.Mapping.MappingID] != nil {
			t.Fatal("verified consumer still owns a journal reference", i)
		}
		curr, err := e.lookupClaim(ctx, q.Candidate)
		must(t, err)
		if curr == nil || curr.UID != claim.UID {
			t.Fatal("shared Claim replaced")
		}
		if i < 2 {
			if releasing(curr) || curr.Spec.Intent != "Reserve" || curr.Spec.RequestID != claim.Spec.RequestID ||
				!e.canUseReservation(ctx, db[peer.Owner.MappingUID].Entries[peer.Mapping.MappingID]) {
				t.Fatal("another consumer lost protection", i)
			}
		} else if !v.handedOff(curr, g.Name) || curr.Spec.RequestID == claim.Spec.RequestID {
			t.Fatal("last consumer did not hand off the original UID to Release")
		}
	}
}
