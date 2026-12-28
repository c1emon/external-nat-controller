//go:build integration

package controller

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
		must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	}
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if len(r.Entries) > 0 || x == nil || x.Spec.Intent != "Release" || x.Spec.RequestID == v.RequestID {
		t.Fatal("handoff")
	}
	must(t, e.complete(ctx, a, db))
	db, err = e.recover(ctx)
	must(t, err)
	must(t, e.complete(ctx, a, db))
	must(t, e.finalizeReleasedClaims(ctx, db, "edge"))
	x.Status = VIPReservationClaimStatus{ObservedGeneration: x.Generation, RequestID: x.Spec.RequestID, Result: "Released"}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	for range 3 {
		must(t, e.finalizeReleasedClaims(ctx, db, "edge"))
	}
	x, err = e.lookupClaim(ctx, p.Candidate)
	if err != nil || x != nil {
		if x == nil {
			t.Fatal(err)
		}
		t.Fatal("retained", x.Generation, x.Status.ObservedGeneration, hasNATFinalizer(x), x.DeletionTimestamp != nil, claimConfirmed(x, "Released"), releaseID(x) != "")
	}
}

func TestRecheckBlocksRelease(t *testing.T) {
	t.Run("changed first revision", func(t *testing.T) { testUnsafeRead(t, 1) })
	t.Run("second read risk", func(t *testing.T) { testUnsafeRead(t, 2) })
}

func testUnsafeRead(t *testing.T, onRead int32) {
	var reads atomic.Int32
	e, g, a, db, p, _ := interceptedFixture(t, "Cooperative", func(w http.ResponseWriter, req *http.Request, h http.Handler) bool {
		switch req.URL.Path {
		case gateway.Root + "check":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","revision":"10","results":[]}`))
			return true
		case gateway.Root + "observe":
			if reads.Add(1) == onRead {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				var o gateway.Observation
				if json.Unmarshal(rec.Body.Bytes(), &o) != nil {
					t.Error("fixture")
				}
				o.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "UnexpectedTarget"}}
				if onRead == 1 {
					rev := "11"
					o.Revision = &rev
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.MarshalWrite(w, o)
				return true
			}
		}
		return false
	})
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db}
	f, err := e.managed(ctx, g, candidates(), &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error { return c.run(ctx, cl, f) })
	if err != nil || !f.InvalidatedRead || f.Additional == nil || len(f.Additional.Risks) != 1 {
		t.Fatal("unsafe refresh")
	}
	must(t, c.exit(ctx, f))
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if !v.RiskUnknown || !releasing(x) || x.Spec.Intent != "Reserve" {
		t.Fatal("release after invalidated read")
	}
}

func TestReleaseDeletionBeforeHandoff(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	x.Spec.RequestID = releaseID(x)
	x.Spec.Intent = "Release"
	must(t, e.Client.Update(ctx, x))
	must(t, e.Client.Delete(ctx, x))
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	must(t, e.refreshClaims(ctx, db))
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	if len(r.Entries) != 0 {
		t.Fatal("stuck Release")
	}
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x.Generation != 3 || x.DeletionTimestamp == nil {
		t.Fatal("fixture")
	}
	x.Status = VIPReservationClaimStatus{ObservedGeneration: 2, RequestID: x.Spec.RequestID, Result: "Released"}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	must(t, e.finalizeReleasedClaims(ctx, db, "edge"))
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x == nil {
		t.Fatal("stale LB ack")
	}
	x.Status.ObservedGeneration = 3
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	must(t, e.finalizeReleasedClaims(ctx, db, "edge"))
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x != nil {
		t.Fatal("retained")
	}
}

func TestFirstReadBlocksRelease(t *testing.T) {
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	f, err := e.poll(ctx, g, nil)
	must(t, err)
	risk := f
	risk.Observation.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "UnexpectedTarget"}}
	v.checkRisk(risk, true)
	must(t, e.changedRecord(ctx, r))
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	v.checkRisk(mapping.Facts{}, true)
	must(t, e.handoffReservation(ctx, db, r, v, gateway.Observation{}, yieldReference, nil))
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if !v.risky() || x.Spec.Intent != "Reserve" {
		t.Fatal("released offline")
	}
	v.checkRisk(f, true)
	must(t, e.changedRecord(ctx, r))
	must(t, e.handoffReservation(ctx, db, r, v, f.Observation, yieldReference, nil))
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x.Spec.Intent != "Release" {
		t.Fatal("still blocked after complete read")
	}
}
