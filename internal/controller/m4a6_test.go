//go:build integration && m2 && m4a2 && m4a4 && m4a5 && linux && amd64

package controller

import (
	"sync"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Same build tags and disposable lab as TestM4A5. Keep the gate inside
// the test transport. The API server and real LB see the original request.
func TestM4A6(t *testing.T) {
	runDynamicLab(t, "ENAT_M4A6", newClaimBarrier())
}

func (l *pairLab) cancelUnsubmitted(g *api.NATGateway, b *claimBarrier) {
	resume := sync.OnceFunc(func() { close(b.resume) })
	defer resume()
	revision := l.empty()
	l.createPair("m4a6-cancel", api.MappingGroup{Families: []api.Family{"IPv4"}, Protocols: []api.Protocol{"TCP"}})
	select {
	case <-b.created:
	case <-time.After(100 * time.Second):
		l.Fatal("missing real Claim creation")
	}
	ca := &core.ConfigMap{ObjectMeta: labObject(string(g.Spec.CARef))}
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(l.T, l.k.Delete(l.ctx, ca, client.Preconditions{UID: &ca.UID, ResourceVersion: &ca.ResourceVersion}))
	resume()
	if err := <-b.result; err != nil {
		l.Fatalf("Claim creation request cancelled at CA barrier: %v", err)
	}
	l.offline()

	var old pairEndpoint
	read := func(result string) bool {
		r := l.record(l.app)
		if len(r.Entries) != 1 {
			l.Fatal("expected one cancellation entry")
		}
		for id, v := range r.Entries {
			if v.Base != "" || v.Version != "" || v.Op != nil || v.CreateOp != nil || v.Review != nil || v.risky() || v.RenewID != "" ||
				v.Mapping.TargetAddress != pairVIP || v.Mapping.Protocol != "TCP" {
				l.Fatal("unexpected dispatch or risk before cancellation")
			}
			var x VIPReservationClaim
			must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: endpointName(v.Candidate)}, &x))
			if old.id != "" && (old.id != id || old.journalUID != r.UID || x.UID != old.claim.UID || !x.Spec.Equal(old.claim.Spec)) {
				l.Fatal("changed binding before cancellation")
			}
			if v.Creating || !v.matchesClaim(&x) || !claimConfirmed(&x, result) || v.Invalidated != (result == "Invalidated") {
				return false
			}
			old = pairEndpoint{id: id, claim: x, secret: client.ObjectKeyFromObject(r.secret), journalUID: r.UID, unsubmittedRevision: revision}
		}
		return true
	}
	l.wait("bound unsubmitted reservation", func() bool { return read("Reserved") })
	if l.empty() != revision {
		l.Fatal("device changed while binding unsubmitted Claim")
	}
	l.checkpoint("cancel-invalidate")
	l.wait("real invalidation before cancellation", func() bool { return read("Invalidated") })
	l.offline()
	if l.removePair(old) != revision {
		l.Fatal("device changed during offline cancellation")
	}
	l.offline()
	l.checkpoint("cancel-empty")
	l.create(&core.ConfigMap{ObjectMeta: labObject(ca.Name), Data: ca.Data})
	l.wait("management restored after cancellation", func() bool {
		var current api.NATGateway
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(g), &current))
		return current.UID == g.UID && meta.IsStatusConditionTrue(current.Status.Conditions, "Ready")
	})
}
