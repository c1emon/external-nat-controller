//go:build integration

package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestReserve(t *testing.T) {
	e, _, a, db, p, d := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if x == nil || !v.matches(x) || x.Spec.LoadBalancerClass != fixtureLBClass || e.protected(ctx, v) {
		t.Fatal("reserve")
	}
	if x.Spec.Requester != fixtureController || !x.Spec.RequireAllocated || x.Spec.ReleasePolicy != "Explicit" || x.Annotations["incus-lb.clemon.icu/unstarted"] != "v1" {
		t.Fatal("missing explicit Claim initialization")
	}
	x.Status = VIPReservationClaimStatus{RequestID: v.RequestID, ObservedGeneration: 2, Result: "Reserved"}
	must(t, e.Client.Status().Update(ctx, x))
	if e.protected(ctx, v) {
		t.Fatal("wrong generation")
	}
	x.Status.ObservedGeneration = 1
	must(t, e.Client.Status().Update(ctx, x))
	if !e.protected(ctx, v) {
		t.Fatal("missing confirmation")
	}
	other := p.Candidate
	other.Owner.ServiceUID = "other"
	other.Mapping.TargetPort++
	if _, ok := db.share(other); ok {
		t.Fatal("replacement")
	}
	x.Status.Result = "Invalidated"
	must(t, e.Client.Status().Update(ctx, x))
	must(t, e.refresh(ctx, db))
	if !v.Cleaning || e.protected(ctx, v) || len(d.Calls()) > 0 {
		t.Fatal("invalidation")
	}
	original := v.RequestID
	v.Withdrawn = true
	must(t, e.persist(ctx, r))
	must(t, e.renew(ctx, r, v, func() bool { return true }))
	if v.RequestID == original || e.protected(ctx, v) {
		t.Fatal("stale confirmation")
	}
}

func TestReserveDeletedBeforeBind(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	v.ReservationUID = ""
	v.ReservationGeneration = 0
	v.Creating = true
	must(t, e.persist(ctx, r))
	must(t, e.Client.Delete(ctx, x))
	must(t, e.refresh(ctx, db))
	if v.Creating || v.ReservationUID != string(x.UID) || v.ReservationGeneration != 2 || e.protected(ctx, v) {
		t.Fatal("lost in-flight reserve")
	}
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	for range 2 {
		must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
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
	e.Writer = w
	prepare := func() error { return e.prepare(ctx, db, a, p, func() bool { return true }) }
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
	must(t, e.persist(ctx, r))
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	x.Spec.RequestID = v.RenewID
	must(t, e.Client.Update(ctx, x))
	must(t, e.Client.Delete(ctx, x))
	db, err = e.recover(ctx)
	must(t, err)
	must(t, e.refresh(ctx, db))
	got := db[string(a.UID)].Entries[p.Mapping.MappingID]
	if got.ReservationGeneration != 3 || got.RequestID != v.RenewID || e.protected(ctx, got) {
		t.Fatal("unbound renewal")
	}
}
