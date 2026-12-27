//go:build integration

package controller

import (
	"context"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A removed API route returns 404 on both the item and collection URLs.
type missingClaimRoute struct{ client.Reader }

func (r missingClaimRoute) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if _, ok := o.(*VIPReservationClaim); ok {
		return apierrors.NewNotFound(claimGV.WithResource("vipreservationclaims").GroupResource(), key.Name)
	}
	return r.Reader.Get(ctx, key, o, opts...)
}

func (r missingClaimRoute) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*VIPReservationClaimList); ok {
		return apierrors.NewNotFound(claimGV.WithResource("vipreservationclaims").GroupResource(), "")
	}
	return r.Reader.List(ctx, list, opts...)
}

func mixedIndependentPlan(t *testing.T, e *Engine, p mapping.Plan) mapping.Plan {
	t.Helper()
	ctx := t.Context()
	var src core.ConfigMap
	must(t, e.Client.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: PolicyName}, &src))
	src.Data["policy.yaml"] = fixturePolicy("Cooperative") + "\n  byClass: {example.org/other: Independent}"
	must(t, e.Client.Update(ctx, &src))
	s := e.sync(ctx, func(Snapshot) bool { return true })
	if !s.Current || !s.Policy.Cooperative() || s.Policy.VIP.ByClass["example.org/other"] != "Independent" {
		t.Fatal("mixed policy was not committed")
	}
	p.PolicyVersion = s.Version
	p.Reservation, p.Owner.Class, p.Owner.ServiceUID = "Independent", "example.org/other", "successor"
	m, err := mapping.Identify(p.Owner, p.Mapping)
	must(t, err)
	p.Mapping = m
	return p
}

func TestClaimIsolationMissingRoute(t *testing.T) {
	e, g, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	next := mixedIndependentPlan(t, e, p)
	p.PolicyVersion = next.PolicyVersion
	broken := withTestWriter(e, e.Writer)
	broken.Reader = missingClaimRoute{e.Reader}
	current := func() bool { return true }
	for _, plan := range []mapping.Plan{p, next} {
		must(t, broken.prepareReservation(ctx, db, a, plan, current))
		status := broken.results(ctx, mapping.Request{App: a, Gateway: g}, []mapping.Plan{plan}, db, mapping.Facts{}, true)
		if len(status.Decisions) != 1 || status.Decisions[0].Reason != "ClaimUnavailable" {
			t.Fatal("missing API diagnostic", status.Decisions)
		}
		if len(db[string(a.UID)].Entries) != 0 {
			t.Fatalf("%s prepared when the Claim API was unavailable", plan.Reservation)
		}
	}
	// A real name miss with a successful empty list must still make progress.
	must(t, e.prepareReservation(ctx, db, a, next, current))
	v := db[string(a.UID)].Entries[next.Mapping.MappingID]
	status := broken.results(ctx, mapping.Request{App: a, Gateway: g}, []mapping.Plan{next}, db, mapping.Facts{}, true)
	if len(status.Decisions) != 1 || status.Decisions[0].Reason != "ClaimUnavailable" {
		t.Fatal("existing entry missing diagnostic", status.Decisions)
	}
	if v == nil || !e.canUseReservation(ctx, v) || broken.canUseReservation(ctx, v) {
		t.Fatal("Independent must distinguish a missing Claim from a missing API")
	}
}

func TestClaimIsolationSharedEndpoint(t *testing.T) {
	e, g, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	next := mixedIndependentPlan(t, e, p)
	p.PolicyVersion = next.PolicyVersion
	current := func() bool { return true }
	ref := responsibility{Candidate: p.Candidate, Service: target(a), Requester: "system:serviceaccount:example:consumer", Intent: "Reserve", RequestID: fresh()}
	other := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{
		Name: "ext-example-same-endpoint", Finalizers: []string{"example.org/protection"}, Annotations: map[string]string{unstarted: "v1"},
	}, Spec: ref.claimSpec()}
	must(t, e.Client.Create(ctx, other))
	reserved := func(c *VIPReservationClaim) {
		t.Helper()
		delete(c.Annotations, unstarted) // simulated LB initialization
		must(t, e.Client.Update(ctx, c))
		c.Status = VIPReservationClaimStatus{RequestID: c.Spec.RequestID, ObservedGeneration: c.Generation, Result: "Reserved"}
		must(t, fixtureAdmin(e).Status().Update(ctx, c))
	}
	reserved(other)
	must(t, e.prepareReservation(ctx, db, a, p, current))
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if v == nil || x == nil || x.UID == other.UID || !v.matchesClaim(x) || e.canUseReservation(ctx, v) {
		t.Fatal("an independent consumer's Reserved receipt must not authorize NAT")
	}
	reserved(x)
	if !e.canUseReservation(ctx, v) {
		t.Fatal("other consumer prevented our reservation")
	}
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	for range 2 {
		must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, nil))
	}
	db, err = e.recover(ctx)
	must(t, err)
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if len(db[string(a.UID)].Entries) != 0 || x == nil || x.Spec.Intent != "Release" {
		t.Fatal("expected only the handed-off Claim to retain the endpoint")
	}
	blocked := func() {
		t.Helper()
		must(t, e.prepareReservation(ctx, db, a, next, current))
		if len(db[string(a.UID)].Entries) != 0 || e.canUseReservation(ctx, &responsibility{Candidate: next.Candidate}) {
			t.Fatal("Independent bypassed an outstanding Release")
		}
		status := e.results(ctx, mapping.Request{App: a, Gateway: g}, []mapping.Plan{next}, db, mapping.Facts{}, true)
		if len(status.Decisions) != 1 {
			t.Fatal("missing mode decision")
		}
		d := status.Decisions[0]
		if d.Reason != "ReservationModeChangePending" || d.ReservationMode != "Cooperative" || d.DesiredMode != "Independent" {
			t.Fatal("missing prior mode", d)
		}
	}
	blocked()
	x.Status = VIPReservationClaimStatus{RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation, Result: "Released"}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	must(t, e.mark(ctx, x, false))
	blocked()
	must(t, e.finalizeReleasedClaims(ctx, db, ""))
	must(t, e.prepareReservation(ctx, db, a, next, current))
	got := db[string(a.UID)].Entries[next.Mapping.MappingID]
	if got == nil || !e.canUseReservation(ctx, got) || !drained(t, e, db) {
		t.Fatal("other consumer blocked reuse after the NAT Claim disappeared")
	}
	var untouched VIPReservationClaim
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(other), &untouched))
	if untouched.UID != other.UID || untouched.ResourceVersion != other.ResourceVersion {
		t.Fatal("other consumer's Claim changed")
	}
}
