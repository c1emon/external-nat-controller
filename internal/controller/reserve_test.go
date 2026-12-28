//go:build integration

package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestReserve(t *testing.T) {
	e, _, a, db, p, d := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x == nil || !v.matchesClaim(x) || x.Spec.LoadBalancerClass != fixtureLBClass || e.canUseReservation(ctx, v) {
		t.Fatal("reserve")
	}
	if x.Spec.Requester != fixtureController || !x.Spec.RequireAllocated || x.Spec.ReleasePolicy != "Explicit" || x.Annotations["incus-lb.clemon.icu/unstarted"] != "v1" {
		t.Fatal("missing explicit Claim initialization")
	}
	if err := e.Client.Status().Update(ctx, x.DeepCopy()); !apierrors.IsForbidden(err) {
		t.Fatal("fixture controller must not write LB status", err)
	}
	x.Status = VIPReservationClaimStatus{RequestID: v.RequestID, ObservedGeneration: 2, Result: "Reserved"}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	if e.canUseReservation(ctx, v) {
		t.Fatal("wrong generation")
	}
	x.Status.ObservedGeneration = 1
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	if !e.canUseReservation(ctx, v) {
		t.Fatal("missing confirmation")
	}
	other := p.Candidate
	other.Owner.ServiceUID = "other"
	other.Mapping.TargetPort++
	if _, ok := db.share(other); ok {
		t.Fatal("replacement")
	}
	x.Status.Result = "Invalidated"
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	must(t, e.refreshClaims(ctx, db))
	if !v.Cleaning || e.canUseReservation(ctx, v) || len(d.Calls()) > 0 {
		t.Fatal("invalidation")
	}
	original := v.RequestID
	v.Withdrawn = true
	must(t, e.persist(ctx, r))
	must(t, e.renewClaim(ctx, r, v, func() bool { return true }))
	if v.RequestID == original || e.canUseReservation(ctx, v) {
		t.Fatal("stale confirmation")
	}
}

func TestReserveDeletedBeforeBind(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	v.ReservationUID = ""
	v.ReservationGeneration = 0
	v.RequestGeneration = 0
	v.Creating = true
	must(t, e.persist(ctx, r))
	must(t, e.Client.Delete(ctx, x))
	must(t, e.refreshClaims(ctx, db))
	if v.Creating || v.ReservationUID != string(x.UID) || v.ReservationGeneration != 2 || e.canUseReservation(ctx, v) {
		t.Fatal("lost in-flight reserve")
	}
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	for range 2 {
		must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	}
	if len(r.Entries) != 0 {
		t.Fatal("stuck handoff")
	}
}

type deniedReserve struct {
	client.Writer
	err   error
	calls int
}

func (w *deniedReserve) Create(ctx context.Context, o client.Object, opts ...client.CreateOption) error {
	if _, ok := o.(*VIPReservationClaim); ok {
		w.calls++
		return w.err
	}
	return w.Writer.Create(ctx, o, opts...)
}

func TestReserveDefinitiveRejection(t *testing.T) {
	e, _, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	r := db[string(a.UID)]
	w := &deniedReserve{Writer: e.Writer, err: apierrors.NewForbidden(claimGV.WithResource("vipreservationclaims").GroupResource(), "test", errors.New("no access"))}
	e = withTestWriter(e, w)
	prepare := func() error { return e.prepareReservation(ctx, db, a, p, func() bool { return true }) }
	must(t, prepare())
	v := r.Entries[p.Mapping.MappingID]
	if v.Creating || v.RetryAfter.IsZero() {
		t.Fatal("definitive refusal")
	}
	must(t, prepare())
	if w.calls != 1 {
		t.Fatal("no backoff")
	}
	v.RetryAfter = time.Time{}
	w.err = context.DeadlineExceeded
	if prepare() == nil || !v.Creating {
		t.Fatal("unknown arrival")
	}
	must(t, prepare())
	if w.calls != 2 {
		t.Fatal("duplicate create")
	}
}

func TestRenewDeletionBeforeBind(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.Invalidated = true
	v.Withdrawn = true
	v.RenewID = fresh()
	// A device observation can land before a new term binds the renewal.
	v.RiskUnknown = true
	must(t, e.persist(ctx, r))
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	x.Spec.RequestID = v.RenewID
	must(t, e.Client.Update(ctx, x))
	must(t, e.Client.Delete(ctx, x))
	db, err = e.recover(ctx)
	must(t, err)
	must(t, e.refreshClaims(ctx, db))
	got := db[string(a.UID)].Entries[p.Mapping.MappingID]
	if !got.RiskUnknown || !got.Invalidated || got.RequestID != v.RequestID {
		t.Fatal("renewal erased unresolved device risk")
	}
	rev := "3"
	got.checkRisk(mapping.Facts{Revision: rev, Observation: gateway.Observation{
		Header: gateway.Header{Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: new(bool), Retiring: new(bool)},
	}}, true)
	must(t, e.persist(ctx, db[string(a.UID)]))
	must(t, e.refreshClaims(ctx, db))
	if got.ReservationGeneration != 3 || got.RequestID != v.RenewID || e.canUseReservation(ctx, got) {
		t.Fatal("unbound renewal")
	}
}

func TestClaimCreateCrashBeforeDispatch(t *testing.T) {
	e, g, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	r := db[string(a.UID)]
	v := &responsibility{Candidate: p.Candidate, Generation: a.Generation, Policy: p.PolicyVersion, Service: target(a), Requester: e.Controller, Intent: "Reserve", RequestID: fresh(), Creating: true}
	r.Entries[p.Mapping.MappingID] = v
	must(t, e.persist(ctx, r))
	id := v.RequestID
	// Crash before POST is indistinguishable from a delayed POST on restart.
	db, err := e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	must(t, e.refreshClaims(ctx, db))
	must(t, e.prepareReservation(ctx, db, a, p, func() bool { return true }))
	s := e.results(ctx, mapping.Request{App: a, Gateway: g}, []mapping.Plan{p}, db, mapping.Facts{}, true)
	if len(s.Decisions) != 1 || s.Decisions[0].Reason != "ClaimCreateUnknown" || v.RequestID != id || !v.Creating {
		t.Fatal("unknown create lost", s.Decisions)
	}
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x != nil {
		t.Fatal("replayed POST")
	}
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, false)
	if v.Withdrawn {
		t.Fatal("lost unresolved creation")
	}
	// Only the original, positively correlated request can resolve the ambiguity online.
	x = &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(p.Candidate), Finalizers: []string{finalizer}, Annotations: map[string]string{unstarted: "v1", termKey: e.writer.term, purpose: r.Gateway}}, Spec: v.claimSpec()}
	must(t, e.Writer.Create(ctx, x))
	must(t, e.refreshClaims(ctx, db))
	if v.Creating || !v.matchesClaim(x) || !v.Cleaning {
		t.Fatal("late create did not bind for cleanup")
	}
}
