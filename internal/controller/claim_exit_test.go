//go:build integration

package controller

import (
	"context"
	"errors"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"net/http"
	"strconv"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type claimExitWriter struct {
	client.Writer
	lostRelease bool
	onDelete    func(*VIPReservationClaim, client.DeleteOptions) error
}

func (w *claimExitWriter) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if err := w.Writer.Update(ctx, obj, opts...); err != nil {
		return err
	}
	if x, ok := obj.(*VIPReservationClaim); ok && w.onDelete == nil && x.Spec.Intent == "Release" {
		w.lostRelease = true
		return errors.New("lost Release reply")
	}
	return nil
}

func (w *claimExitWriter) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	if x, ok := obj.(*VIPReservationClaim); ok && w.onDelete != nil {
		var o client.DeleteOptions
		o.ApplyOptions(opts)
		return w.onDelete(x, o)
	}
	return w.Writer.Delete(ctx, obj, opts...)
}

// Hand off an unconfirmed Reserve, then let both business objects disappear
// before the LB reports Released. The Claim is now the only recovery record.
func orphanedRelease(t *testing.T) (*Engine, *VIPReservationClaim) {
	t.Helper()
	ctx := t.Context()
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	must(t, e.Client.Delete(ctx, a))
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a))
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x == nil {
		t.Fatal("missing Claim after registering release")
	}
	id := releaseID(x)
	if id == "" || len(r.Entries) != 1 || x.Spec.Intent != "Reserve" {
		t.Fatal("release marker alone must not complete handoff")
	}
	w := &claimExitWriter{Writer: e.Writer}
	_ = withTestWriter(e, w).handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil)
	if !w.lostRelease {
		t.Fatal("Release did not reach the API server")
	}
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	if v = r.Entries[p.Mapping.MappingID]; v != nil {
		must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	}
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if len(r.Entries) != 0 || x == nil || x.Spec.Intent != "Release" || x.Spec.RequestID != id || !hasNATFinalizer(x) || x.Annotations[unstarted] != "v1" {
		t.Fatal("lost reply must recover the original Release")
	}
	must(t, e.complete(ctx, a, db))
	db, err = e.recover(ctx)
	must(t, err)
	must(t, e.complete(ctx, a, db))
	must(t, e.Client.Delete(ctx, g))
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
	must(t, e.finishGateway(ctx, g, db))
	for _, o := range []client.Object{a, g} {
		if !apierrors.IsNotFound(e.Reader.Get(ctx, client.ObjectKeyFromObject(o), o)) {
			t.Fatal("fixture retained a business object")
		}
	}
	delete(x.Annotations, unstarted) // LB initialization
	must(t, e.Client.Update(ctx, x))
	x.Status = VIPReservationClaimStatus{ObservedGeneration: x.Generation, RequestID: id, Result: "Released"}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	return e, x
}

type residualRisk struct {
	client.Reader
	endpoint string
}

func (r residualRisk) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if g, ok := l.(*api.NATGatewayList); ok {
		g.Items = []api.NATGateway{{Status: api.NATGatewayStatus{UnsafeEndpoints: []string{r.endpoint}}}}
		return nil
	}
	return r.Reader.List(ctx, l, opts...)
}

func TestClaimGlobalRelease(t *testing.T) {
	ctx := t.Context()
	e, x := orphanedRelease(t)
	key := client.ObjectKeyFromObject(x)
	blocked := withTestWriter(e, e.Writer)
	blocked.Reader = residualRisk{e.Reader, x.Name}
	after, err := blocked.process(ctx, Batch{}, Options{})
	if err != nil || after != 30*time.Second {
		t.Fatal("waiting for device risk should be periodic", after, err)
	}
	must(t, e.Reader.Get(ctx, key, x))
	if !hasNATFinalizer(x) {
		t.Fatal("finalized with outstanding device risk")
	}
	// Stop after the finalizer update, before any DELETE reaches the server.
	w := &claimExitWriter{Writer: e.Writer, onDelete: func(*VIPReservationClaim, client.DeleteOptions) error {
		return errors.New("delete not sent")
	}}
	_ = withTestWriter(e, w).finalizeReleasedClaims(ctx, inventory{}, "")
	x = &VIPReservationClaim{}
	must(t, e.Reader.Get(ctx, key, x))
	if hasNATFinalizer(x) || x.DeletionTimestamp != nil || x.Annotations[unstarted] != "" {
		t.Fatal("global sweep must remove only its finalizer before deletion")
	}
	x.Status.Result = "Unknown"
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	must(t, e.finalizeReleasedClaims(ctx, inventory{}, ""))
	must(t, e.Reader.Get(ctx, key, x))
	x.Status.Result = "Released"
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	deletes := 0
	w.onDelete = func(got *VIPReservationClaim, o client.DeleteOptions) error {
		deletes++
		p := o.Preconditions
		if p == nil || p.UID == nil || *p.UID != x.UID || p.ResourceVersion == nil || *p.ResourceVersion != x.ResourceVersion ||
			o.PropagationPolicy != nil && *o.PropagationPolicy != meta.DeletePropagationBackground {
			t.Fatal("expected original UID and latest resourceVersion on background delete")
		}
		must(t, e.Client.Delete(ctx, got, &o))
		return errors.New("lost delete reply")
	}
	_ = withTestWriter(e, w).finalizeReleasedClaims(ctx, inventory{}, "")
	must(t, e.finalizeReleasedClaims(ctx, inventory{}, ""))
	if deletes != 1 || !apierrors.IsNotFound(e.Reader.Get(ctx, key, x)) {
		t.Fatal("interrupted delete did not converge")
	}
}

func TestClaimTerminatingRelease(t *testing.T) {
	ctx := t.Context()
	e, x := orphanedRelease(t)
	key := client.ObjectKeyFromObject(x)
	// A legacy annotation must not authorize an acknowledgement from generation N-1.
	x.Annotations["external-nat.clemon.icu/released"] = string(x.UID) + "/" + x.Spec.RequestID + "/" + strconv.FormatInt(x.Generation, 10)
	must(t, e.Client.Update(ctx, x))
	must(t, e.Client.Delete(ctx, x))
	must(t, e.finalizeReleasedClaims(ctx, inventory{}, ""))
	must(t, e.Reader.Get(ctx, key, x))
	if x.DeletionTimestamp == nil || !hasNATFinalizer(x) || x.Generation == x.Status.ObservedGeneration {
		t.Fatal("stale receipt removed the finalizer")
	}
	x.Status.ObservedGeneration = x.Generation
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	w := &claimExitWriter{Writer: e.Writer, onDelete: func(*VIPReservationClaim, client.DeleteOptions) error {
		t.Fatal("terminating Claim received another DELETE")
		return nil
	}}
	must(t, withTestWriter(e, w).finalizeReleasedClaims(ctx, inventory{}, ""))
	if !apierrors.IsNotFound(e.Reader.Get(ctx, key, x)) {
		t.Fatal("current Released did not finish the pending deletion")
	}
}

func TestClaimReleaseSuccessor(t *testing.T) {
	ctx := t.Context()
	e, x := orphanedRelease(t)
	must(t, e.mark(ctx, x, false))
	next := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: x.Name, Finalizers: []string{finalizer}, Annotations: map[string]string{unstarted: "v1"}}, Spec: x.Spec}
	next.Spec.Intent, next.Spec.RequestID = "Reserve", fresh()
	w := &claimExitWriter{Writer: e.Writer, onDelete: func(got *VIPReservationClaim, o client.DeleteOptions) error {
		must(t, e.Client.Delete(ctx, x))
		must(t, e.Client.Create(ctx, next))
		err := e.Client.Delete(ctx, got, &o)
		if !apierrors.IsConflict(err) {
			t.Fatalf("expected stale DELETE conflict, got %v", err)
		}
		return err
	}}
	_ = withTestWriter(e, w).finalizeReleasedClaims(ctx, inventory{}, "")
	must(t, e.finalizeReleasedClaims(ctx, inventory{}, ""))
	x = &VIPReservationClaim{}
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(next), x))
	if next.UID == "" || x.UID != next.UID || x.ResourceVersion != next.ResourceVersion || x.DeletionTimestamp != nil {
		t.Fatal("same-name successor was touched")
	}
}

func TestClaimOfflineCancellation(t *testing.T) {
	e, g, a, _, p, _ := interceptedFixture(t, "Cooperative", func(w http.ResponseWriter, _ *http.Request, _ http.Handler) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	ctx := t.Context()
	must(t, e.Client.Delete(ctx, a))
	for range 6 {
		if apierrors.IsNotFound(e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a)) {
			break
		}
		must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
		_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Mappings: []api.NATMapping{*a}}, Options{writeGateway: g.Name})
		if err != nil && !errors.Is(err, errSync) {
			t.Fatal(err)
		}
	}
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x == nil || x.Spec.Intent != "Release" || !hasNATFinalizer(x) || !apierrors.IsNotFound(e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a)) {
		t.Fatal("unsubmitted cancellation waited for management or LB")
	}
}

// The mapping stays live, but its Service is gone before the first write.
// Neither an Invalidated receipt nor an offline gateway requires renewal.
func TestClaimOfflineInvalidatedCancellation(t *testing.T) {
	e, g, a, _, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	x.Status = VIPReservationClaimStatus{Result: "Invalidated", RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	// A management retry skips the online exit phase entirely.
	for range 2 {
		db, err := e.recover(ctx)
		must(t, err)
		c := &cycle{Engine: e, writeEnabled: true, db: db, snap: e.Read(ctx),
			batch: Batch{Name: g.Name, Gateway: g, Mappings: []api.NATMapping{*a}}}
		c.input.Gateway = g
		must(t, c.resolveBatch(ctx))
		_, err = c.offlineExit(ctx)
		must(t, err)
	}
	got, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	db, err := e.recover(ctx)
	must(t, err)
	r := db[string(a.UID)]
	if r == nil || len(r.Entries) != 0 || got == nil || got.UID != x.UID || got.Spec.Intent != "Release" ||
		got.Annotations[releaseKey] != string(x.UID)+"/"+x.Spec.RequestID+"/"+got.Spec.RequestID || !hasNATFinalizer(got) {
		t.Fatal("unsubmitted invalidated reservation waited for management after Service removal")
	}
}
