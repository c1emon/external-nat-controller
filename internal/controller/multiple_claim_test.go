//go:build integration

package controller

import (
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestInvalidatedClaimRetainsSelectedEntry(t *testing.T) {
	ctx := t.Context()
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	port := intstr.FromInt(int(p.Mapping.ExternalPort))
	a.Spec.Mappings[0].ExternalPorts = &port
	must(t, e.Client.Update(ctx, a))
	b := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "peer", Namespace: a.Namespace}, Spec: a.Spec}
	must(t, e.Client.Create(ctx, b))
	must(t, e.start(ctx, b, g, db, 1))
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	signal := func(result string) {
		t.Helper()
		x.Status = VIPReservationClaimStatus{RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation, Result: result}
		must(t, fixtureAdmin(e).Status().Update(ctx, x))
	}
	signal("Reserved")
	original := x.DeepCopy()
	for i, app := range []*api.NATMapping{a, b} {
		q := p
		q.Owner.MappingUID = string(app.UID)
		q.Mapping.ExternalPort += uint16(i + 1)
		q.Mapping, err = mapping.Identify(q.Owner, q.Mapping)
		must(t, err)
		must(t, e.prepareReservation(ctx, db, app, q, func() bool { return true }))
	}
	signal("Invalidated")
	must(t, e.refreshClaims(ctx, db))
	var pending *responsibility
	for _, r := range db {
		for _, v := range r.Entries {
			if !v.Invalidated || !v.matchesClaim(x) {
				t.Fatal("missing shared invalidation")
			}
			if r.AppUID == string(b.UID) {
				pending = v
				v.Base, v.Version = "8", "9"
				v.Op = &operation{ID: fresh(), Term: e.writer.term, Round: fresh(), Kind: "Delete", Expected: "9", Pending: true}
			} else {
				v.withdraw(gateway.Observation{}, true)
			}
		}
		must(t, e.persist(ctx, r))
	}
	// Only the original entry survives the shrink. Keep both applications
	// in the input so live dependency checks cover the full competing set.
	snap := e.Read(ctx)
	in := mapping.Input{Gateway: g, Current: true, PolicyVersion: snap.Version, Requests: []mapping.Request{
		{App: a, Gateway: g, Policy: snap.Policy, Choices: []mapping.Choice{{Options: []mapping.Candidate{p.Candidate}}}},
		{App: b, Gateway: g, Policy: snap.Policy},
	}}
	f, err := e.poll(ctx, g, in.Requests)
	must(t, err)
	c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db, input: in, snap: snap, refs: &authVersions{}}
	// The pending peer currently blocks a new Add. That is not evidence
	// that the surviving entry no longer needs this endpoint.
	for _, facts := range []mapping.Facts{f, {Reason: "Backoff"}} {
		must(t, c.exit(ctx, facts))
		v := db[string(a.UID)].Entries[p.Mapping.MappingID]
		if v == nil || v.RenewID != "" || !v.Invalidated || !pending.Op.Pending {
			t.Fatal("lost or renewed the surviving entry before its peer withdrew")
		}
	}
	pending.withdraw(f.Observation, true)
	if !pending.Withdrawn {
		t.Fatal("peer withdrawal not proven")
	}
	must(t, e.persist(ctx, db[string(b.UID)]))
	must(t, c.exit(ctx, f))
	db, err = e.recover(ctx)
	must(t, err)
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	v := db[string(a.UID)].Entries[p.Mapping.MappingID]
	if x == nil || x.UID != original.UID || releasing(x) || x.Spec.Intent != "Reserve" || x.Spec.RequestID == original.Spec.RequestID ||
		len(db[string(a.UID)].Entries) != 1 || len(db[string(b.UID)].Entries) != 0 || v == nil || !v.matchesClaim(x) {
		t.Fatal("renewal did not hand the original Claim to the surviving entry")
	}
	if v.Invalidated || v.Cleaning || e.reservationReason(ctx, v, true) != "ClaimPending" {
		t.Fatal("new request inherited the old receipt")
	}
	signal("Reserved")
	if !e.canUseReservation(ctx, v) {
		t.Fatal("fresh receipt did not authorize the surviving entry")
	}
}

func TestDeniedPreparationYieldsPublicEntry(t *testing.T) {
	ctx := t.Context()
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.register(&operation{Kind: "Create", Expected: "9", Pending: true})
	reason := "CapacityExceeded"
	v.recordReceipt(gateway.Receipt{Results: []gateway.Result{{MappingID: v.Mapping.MappingID, Outcome: "Rejected", Reason: &reason}}}, nil, time.Now())
	must(t, e.persist(ctx, r))
	next := p
	next.Mapping.TargetAddress = "192.0.2.2"
	var err error
	next.Mapping, err = mapping.Identify(next.Owner, next.Mapping)
	must(t, err)
	snap := e.Read(ctx)
	in := mapping.Input{Gateway: g, Current: true, PolicyVersion: snap.Version, Requests: []mapping.Request{
		{App: a, Gateway: g, Policy: snap.Policy, Choices: []mapping.Choice{{Options: []mapping.Candidate{p.Candidate, next.Candidate}}}},
	}}
	f, err := e.poll(ctx, g, in.Requests)
	must(t, err)
	c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db, input: in, snap: snap, refs: &authVersions{}}
	for _, decision := range []string{"Allow", "Unknown", "Deny"} {
		f.Decisions[p.Mapping.MappingID] = decision
		c.input.Facts = f
		plans, requests := c.input.PlanRequests(c.requestFits)
		remove, err := c.observeEntries(ctx, f, requests)
		must(t, err)
		if len(remove) != 0 {
			t.Fatal("prepared entry must not send Delete")
		}
		must(t, c.exit(ctx, f))
		if decision != "Deny" {
			if v.Cleaning || !v.RetryAfter.After(time.Now()) || v.Rejection != reason || v.ReservationUID == "" {
				t.Fatal("lost Claim or rejection backoff without a definitive check denial")
			}
			continue
		}
		if len(plans) != 1 || plans[0].Action != mapping.Add || plans[0].Mapping.MappingID != next.Mapping.MappingID {
			t.Fatal("eligible alternative was not selected")
		}
		must(t, c.exit(ctx, f))
		must(t, c.preparePlan(ctx, a, plans[0], 1))
	}
	db, err = e.recover(ctx)
	must(t, err)
	old, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	r = db[string(a.UID)]
	if old == nil || !v.handedOff(old, g.Name) || len(r.Entries) != 1 || r.Entries[next.Mapping.MappingID] == nil {
		t.Fatal("denied preparation still holds the public entry, or lost its Claim before handoff")
	}
}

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
			must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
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
