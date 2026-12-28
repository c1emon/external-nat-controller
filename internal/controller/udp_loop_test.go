//go:build integration

package controller

import (
	"net/http"
	"sync/atomic"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// One journal, two claims. Drop only the first withdrawal reply and restart
// while the device is unreachable. The surviving endpoint must not be replayed.
func TestStaticPairRecovery(t *testing.T) {
	ctx := t.Context()
	cfg, c := localAPIAt(t, "", true)
	cfg.QPS, cfg.Burst = 500, 500
	seedSnapshot(t, c, true)
	installClaimPolicyPatch(t, cfg, c, labConsumerPatch)
	lb := simulatedLB(t, cfg, c)
	manager := fixtureManagerConfig(t, cfg, true)
	d := gatewaytest.NewWithProtocols("TCP", "UDP")
	var offline, drop atomic.Bool
	var writes, failed, operations atomic.Int32
	config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			failed.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == gateway.Root+"apply" {
			writes.Add(1)
			if !countApply(t, w, r, &operations) {
				return
			}
			if drop.CompareAndSwap(true, false) {
				offline.Store(true)
				d.DropNextApply()
			}
		}
		d.ServeHTTP(w, r)
	}))
	g := setupDevice(t, c, config, auth)
	g.Spec.Policies[0].AllowedProtocols = []string{"TCP", "UDP"}
	start := func() func() {
		return startLabManager(t, cfg, manager, Options{Namespace: "default", Controller: fixtureController, ClaimAccess: true, writeGateway: "edge"})
	}
	stop := start()
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": fixturePolicy("Cooperative")}}))
	class := fixtureLBClass
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "pair", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", LoadBalancerClass: &class, ExternalTrafficPolicy: "Local",
		Ports: []core.ServicePort{{Name: "tcp", Port: 56301, Protocol: "TCP"}, {Name: "udp", Port: 56301, Protocol: "UDP"}}}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	must(t, c.Status().Update(ctx, svc))
	checkPairAdmission(t, manager, c, svc)
	must(t, c.Create(ctx, g))
	eventually(t, "gateway confirmation", func() bool {
		return c.Get(ctx, client.ObjectKey{Name: g.Name}, g) == nil && hasNATFinalizer(g) && g.Status.ConfirmationID != ""
	})
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
	port := intstr.FromInt(56301)
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "pair", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: api.Name(svc.Name)}, Mappings: []api.MappingGroup{{ServicePorts: &port}}}}
	must(t, c.Create(ctx, a))
	key := client.ObjectKeyFromObject(a)
	getClaim := func(protocol, intent string) *VIPReservationClaim {
		var x *VIPReservationClaim
		eventually(t, protocol+" "+intent, func() bool {
			var l VIPReservationClaimList
			if c.List(ctx, &l) != nil {
				return false
			}
			for i := range l.Items {
				v := &l.Items[i]
				if v.Spec.Protocol == protocol && v.Spec.Intent == intent && hasNATFinalizer(v) {
					x = v
					return true
				}
			}
			return false
		})
		if x.Spec.ServicePort != 56301 || x.Spec.ServiceRef == nil || x.Spec.ServiceRef.UID != string(svc.UID) || x.Spec.VIP != "192.0.2.1" {
			t.Fatal("wrong endpoint")
		}
		return x
	}
	grant := func(proto string) *VIPReservationClaim {
		x := getClaim(proto, "Reserve")
		seedProtection(t, lb, x)
		before := x.DeepCopy()
		delete(x.Annotations, unstarted)
		must(t, lb.Patch(ctx, x, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})))
		writeReceipt(t, lb, x, "Reserved", x.Spec.RequestID, x.Generation)
		return x
	}
	release := func(old *VIPReservationClaim) {
		x := getClaim(old.Spec.Protocol, "Release")
		if x.UID != old.UID || x.Spec.RequestID == old.Spec.RequestID {
			t.Fatal("release identity")
		}
		writeReceipt(t, lb, x, "Released", x.Spec.RequestID, x.Generation)
		eventually(t, "claim finalized", func() bool {
			return errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(x), &VIPReservationClaim{}))
		})
	}
	active := func(n int) map[string]api.MappingResult {
		var byProtocol map[string]api.MappingResult
		eventually(t, "verified endpoint set", func() bool {
			if c.Get(ctx, key, a) != nil || a.Status.ObservedGeneration != a.Generation || len(a.Status.Mappings) != n {
				return false
			}
			byProtocol = map[string]api.MappingResult{}
			for _, m := range a.Status.Mappings {
				if len(m.Endpoints) != 1 || m.Endpoints[0].RuntimeVerified != "True" || m.Endpoints[0].Eligible != "True" {
					return false
				}
				byProtocol[m.Protocol] = m
			}
			return len(byProtocol) == n
		})
		return byProtocol
	}
	selectProtocols := func(protocols ...api.Protocol) {
		eventually(t, "update protocol selection", func() bool {
			if c.Get(ctx, key, a) != nil {
				return false
			}
			a.Spec.Mappings[0].Protocols = protocols
			err := c.Update(ctx, a)
			if errors.IsConflict(err) {
				return false
			}
			must(t, err)
			return true
		})
	}
	unchanged := func(claim *VIPReservationClaim, old, now api.MappingResult) {
		x := getClaim(claim.Spec.Protocol, "Reserve")
		if x.UID != claim.UID || x.Spec.RequestID != claim.Spec.RequestID || old.MappingID != now.MappingID || old.MappingVersion != now.MappingVersion ||
			len(now.Endpoints) != 1 || old.Endpoints[0].EndpointVersion != now.Endpoints[0].EndpointVersion || old.Endpoints[0].LastAppliedAt != now.Endpoints[0].LastAppliedAt {
			t.Fatal("survivor was replaced")
		}
	}
	tcp, udp := grant("TCP"), grant("UDP")
	pair := active(2)
	// Both grants can reach the manager before a single dispatch.
	initialWrites := writes.Load()
	if tcp.Name == udp.Name || pair["TCP"].MappingID == pair["UDP"].MappingID || operations.Load() != 2 || initialWrites < 1 || initialWrites > 2 {
		t.Fatal("pair identity")
	}
	drop.Store(true)
	selectProtocols("TCP")
	eventually(t, "pending UDP delete", func() bool {
		return offline.Load() && writes.Load() == initialWrites+1 && operations.Load() == 3 && c.Get(ctx, client.ObjectKey{Name: g.Name}, g) == nil && g.Status.PendingRound == ""
	})
	stop()
	before := failed.Load()
	start()
	eventually(t, "offline restart", func() bool { return failed.Load() > before })
	var saved core.Secret
	must(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: prefix + string(a.UID)}, &saved))
	record, err := decode(&saved)
	must(t, err)
	pending := record.Entries[pair["UDP"].MappingID]
	kept := record.Entries[pair["TCP"].MappingID]
	if pending == nil || pending.Op == nil || pending.Op.Kind != "Delete" || !pending.Op.Pending || pending.Withdrawn || kept == nil || kept.Cleaning || getClaim("UDP", "Reserve").UID != udp.UID {
		t.Fatal("lost mixed journal")
	}
	offline.Store(false)
	release(udp)
	unchanged(tcp, pair["TCP"], active(1)["TCP"])
	if writes.Load() != initialWrites+1 || operations.Load() != 3 {
		t.Fatal("replayed withdrawal")
	}
	selectProtocols("TCP", "UDP")
	udp = grant("UDP")
	pair = active(2)
	selectProtocols("UDP")
	release(tcp)
	unchanged(udp, pair["UDP"], active(1)["UDP"])
	must(t, c.Delete(ctx, a))
	release(udp)
	eventually(t, "application removed", func() bool { return errors.IsNotFound(c.Get(ctx, key, a)) })
	if writes.Load() != initialWrites+4 || operations.Load() != 6 {
		t.Fatal("unexpected apply count", writes.Load(), operations.Load())
	}
}
