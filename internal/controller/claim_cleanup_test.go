//go:build integration

package controller

import (
	"context"
	"errors"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type deniedClaimUpdates struct {
	client.Writer
	attempts int
}

func (w *deniedClaimUpdates) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if x, ok := obj.(*VIPReservationClaim); ok {
		w.attempts++
		return apierrors.NewForbidden(claimGV.WithResource("vipreservationclaims").GroupResource(), x.Name, errors.New("denied"))
	}
	return w.Writer.Update(ctx, obj, opts...)
}

// The current gateway has both a live mapping and a never-dispatched
// reservation. Neither metadata failure may prevent deleting the live rule.
func TestClaimDeniedUpdateAllowsDeviceCleanup(t *testing.T) {
	for _, stage := range []string{"release-marker", "takeover", "release-spec", "broken-marker"} {
		t.Run(stage, func(t *testing.T) {
			e, g, a, db, p, d := fixture(t, "Cooperative")
			ctx := t.Context()
			r := db[string(a.UID)]
			active := r.Entries[p.Mapping.MappingID]
			x, err := e.lookupClaim(ctx, p.Candidate)
			must(t, err)
			x.Status = VIPReservationClaimStatus{RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation, Result: "Reserved"}
			must(t, fixtureAdmin(e).Status().Update(ctx, x))
			current := func() bool { return true }
			_, err = e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
				return e.submit(ctx, cl, g, db, a, active, f, current)
			})
			must(t, err)
			if active.Version == "" {
				t.Fatal("live rule not installed")
			}
			q := p
			q.Mapping.ExternalPort++
			q.Mapping.TargetPort++
			q.Mapping, err = mapping.Identify(q.Owner, q.Mapping)
			must(t, err)
			must(t, e.prepareReservation(ctx, db, a, q, current))
			pending := r.Entries[q.Mapping.MappingID]
			if pending == nil || pending.ReservationUID == "" {
				t.Fatal("missing pending reservation")
			}
			if stage == "takeover" {
				x.Annotations[termKey] = "old-term"
				must(t, e.Client.Update(ctx, x))
				x.Status.Result = "Invalidated"
				must(t, fixtureAdmin(e).Status().Update(ctx, x))
			}
			if stage == "release-spec" {
				pending.Cleaning = true
				pending.withdraw(gateway.Observation{}, true)
				must(t, e.persist(ctx, r))
				must(t, e.handoffReservation(ctx, db, r, pending, gateway.Observation{}, nil))
			}
			if stage == "broken-marker" {
				y, err := e.lookupClaim(ctx, q.Candidate)
				must(t, err)
				y.Annotations[releaseKey] = ""
				must(t, e.Client.Update(ctx, y))
			}
			must(t, e.Client.Delete(ctx, a))
			blocked := &deniedClaimUpdates{Writer: e.Writer}
			engine := withTestWriter(e, blocked)
			step := func(controller *Engine) {
				t.Helper()
				must(t, e.Client.Get(ctx, client.ObjectKeyFromObject(g), g))
				must(t, e.Client.Get(ctx, client.ObjectKeyFromObject(a), a))
				_, err := controller.process(ctx, Batch{Name: g.Name, Gateway: g, Mappings: []api.NATMapping{*a}}, Options{writeGateway: g.Name})
				must(t, err)
			}
			step(engine)
			db, err = e.recover(ctx)
			must(t, err)
			r = db[string(a.UID)]
			saved := r.Entries[p.Mapping.MappingID]
			if stage != "broken-marker" && blocked.attempts == 0 || saved == nil || saved.Op == nil || saved.Op.Kind != "Delete" || saved.Op.Outcome != "Deleted" || stage == "takeover" && !saved.Invalidated {
				t.Fatal("Claim metadata failure prevented safe device cleanup", d.Calls())
			}
			if r.Entries[q.Mapping.MappingID] == nil {
				t.Fatal("lost release responsibility")
			}
			y, err := e.lookupClaim(ctx, q.Candidate)
			must(t, err)
			if y == nil || y.Spec.Intent != "Reserve" || y.Spec.RequestID != pending.RequestID {
				t.Fatal("lost original request")
			}
			if stage == "broken-marker" {
				if !releasing(y) || blocked.attempts != 0 {
					t.Fatal("rewrote invalid marker")
				}
				delete(y.Annotations, releaseKey)
				must(t, e.Client.Update(ctx, y))
			}
			for range 2 {
				step(e)
			}
			y, err = e.lookupClaim(ctx, q.Candidate)
			must(t, err)
			if y == nil || !pending.handedOff(y, g.Name) {
				t.Fatal("handoff did not resume")
			}
		})
	}
}
