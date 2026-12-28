//go:build integration

package controller

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestDualStackDNAT(t *testing.T) {
	runDualStack(t, gatewaytest.NewStatic([]string{"10.40.0.2", "fd40::2"}, "TCP", "UDP"))
}

type dualKey struct{ family, protocol string }

// Exercise both the in-memory gateway and the opt-in PHP peer with the same
// manager, admission, receipts, loss of a committed reply and stored journal.
func runDualStack(t *testing.T, peer http.Handler) {
	runDualScenario(t, peer, nil)
}

// A peer that can change its simulated WAN facts also exercises a mode
// switch with no IPv6 WAN ownership during the Firewall phase.
func runDualScenario(t *testing.T, peer http.Handler, facts func(string)) {
	ctx := t.Context()
	v6 := "fd92::40"
	if facts != nil {
		v6 = "2606:4700:1::40"
	}
	cidr := api.Name(v6 + "/128")
	cfg, c := fixtureAPI(t, "", true, "10.96.0.0/16,fd96::/112")
	cfg.QPS, cfg.Burst = 500, 500
	seedSnapshot(t, c, true)
	installClaimPolicyPatch(t, cfg, c, labConsumerPatch)
	lb := simulatedLB(t, cfg, c)
	manager := fixtureManagerConfig(t, cfg, true)
	var lose, offline atomic.Bool
	lost := make(chan gateway.Receipt, 1)
	var writes, blocked, operations atomic.Int32
	config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			blocked.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == gateway.Root+"apply" {
			writes.Add(1)
			raw, err := io.ReadAll(r.Body)
			var req gateway.ApplyRequest
			if err != nil || json.Unmarshal(raw, &req) != nil || !req.Valid() || len(req.Delete) > 0 && len(req.Upsert) > 0 {
				t.Error("malformed or mixed write")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			operations.Add(int32(len(req.Delete) + len(req.Upsert)))
			r.Body = io.NopCloser(bytes.NewReader(raw))
			if lose.CompareAndSwap(true, false) {
				// The peer must really process the write. Discard its response.
				rec := httptest.NewRecorder()
				peer.ServeHTTP(rec, r)
				var receipt gateway.Receipt
				if rec.Code != http.StatusOK || gateway.Decode(rec.Body.Bytes(), &receipt, false) != nil {
					t.Error("unexpected discarded reply")
				}
				offline.Store(true)
				lost <- receipt
				panic(http.ErrAbortHandler)
			}
		}
		peer.ServeHTTP(w, r)
	}))
	observer, err := gateway.New(config, auth)
	must(t, err)
	t.Cleanup(observer.Close)
	_, err = observer.Capabilities(ctx)
	must(t, err)
	witness := releaseWitness{reader: c, observe: observer.Observe, failed: make(chan struct{})}
	manager.Wrap(witness.wrap)
	g := setupDevice(t, c, config, auth)
	g.Spec.ExternalIPGroups = []api.ExternalIPGroup{
		{Name: "public4", Family: "IPv4", Addresses: []api.Name{"10.40.0.2"}},
		{Name: "public6", Family: "IPv6", Addresses: []api.Name{"fd40:0:0::2"}},
	}
	g.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{CIDRs: []api.Name{cidr}, Mode: "DNAT"}}}
	if facts != nil {
		g.Spec.Policies[0].AllowedModes = []string{"DNAT", "Firewall"}
	}
	g.Spec.Policies[0].AllowedExternalIPGroups = []string{"public4", "public6"}
	g.Spec.Policies[0].AllowedProtocols = []string{"TCP", "UDP"}
	g.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"10.92.0.40/32", cidr}
	start := func() func() {
		return startLabManager(t, cfg, manager, Options{Namespace: "default", Controller: fixtureController, ClaimAccess: true, writeGateway: g.Name})
	}
	stop := start()
	policy := "defaultFamilies: [IPv4, IPv6]\nvipReservation:\n  default: Cooperative\n  deployments:\n    - class: " + fixtureLBClass + "\n      allowedVIPCIDRs: [10.92.0.40/32, '" + string(cidr) + "']\n      watchNamespaces: [default]"
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": policy}}))
	class := fixtureLBClass
	dual := core.IPFamilyPolicyRequireDualStack
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "dual", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", LoadBalancerClass: &class, ExternalTrafficPolicy: "Local",
		IPFamilyPolicy: &dual, IPFamilies: []core.IPFamily{core.IPv4Protocol, core.IPv6Protocol},
		Ports: []core.ServicePort{{Name: "tcp", Port: 56301, Protocol: "TCP"}, {Name: "udp", Port: 56301, Protocol: "UDP"}}}}
	must(t, c.Create(ctx, svc))
	if len(svc.Spec.ClusterIPs) != 2 {
		t.Fatal("expected dual-stack Service allocation")
	}
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: v6}, {IP: "10.92.0.40"}}
	must(t, c.Status().Update(ctx, svc))
	checkPairAdmission(t, manager, c, svc)
	must(t, c.Create(ctx, g))
	eventually(t, "dual gateway confirmation", func() bool {
		return c.Get(ctx, client.ObjectKey{Name: g.Name}, g) == nil && g.Status.ConfirmationID != "" && hasNATFinalizer(g)
	})
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm", Namespace: "default"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
	port := intstr.FromInt(56301)
	group := func(f api.Family, p ...api.Protocol) api.MappingGroup {
		return api.MappingGroup{ServicePorts: &port, Families: []api.Family{f}, Protocols: p}
	}
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "dual", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "dual"}, Mappings: []api.MappingGroup{{ServicePorts: &port}}}}
	must(t, c.Create(ctx, a))
	key := client.ObjectKeyFromObject(a)
	change := func(groups ...api.MappingGroup) {
		eventually(t, "update groups", func() bool {
			must(t, c.Get(ctx, key, a))
			a.Spec.Mappings = groups
			err := c.Update(ctx, a)
			if errors.IsConflict(err) {
				return false
			}
			must(t, err)
			return true
		})
	}
	vip := map[string]string{"IPv4": "10.92.0.40", "IPv6": v6}
	wan := map[string]string{"IPv4": "10.40.0.2", "IPv6": "fd40::2"}
	claim := func(k dualKey, intent string) *VIPReservationClaim {
		var x *VIPReservationClaim
		eventually(t, k.family+" "+k.protocol+" "+intent, func() bool {
			var list VIPReservationClaimList
			must(t, c.List(ctx, &list))
			for i := range list.Items {
				v := &list.Items[i]
				if v.Spec.VIP == vip[k.family] && v.Spec.Protocol == k.protocol && v.Spec.Intent == intent && hasNATFinalizer(v) {
					x = v
					return true
				}
			}
			return false
		})
		if x.Spec.ServiceRef == nil || x.Spec.ServiceRef.UID != string(svc.UID) || x.Spec.ServicePort != 56301 {
			t.Fatal("unexpected claim", k)
		}
		return x
	}
	saved := map[dualKey]*VIPReservationClaim{}
	grant := func(keys ...dualKey) {
		for _, k := range keys {
			x := claim(k, "Reserve")
			seedProtection(t, lb, x)
			before := x.DeepCopy()
			delete(x.Annotations, unstarted)
			must(t, lb.Patch(ctx, x, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})))
			writeReceipt(t, lb, x, "Reserved", x.Spec.RequestID, x.Generation)
			saved[k] = x
		}
	}
	live := map[dualKey]api.MappingResult{}
	switching := false
	release := func(keys ...dualKey) {
		for _, k := range keys {
			x := claim(k, "Release")
			old := saved[k]
			if x.UID != old.UID || x.Spec.RequestID == old.Spec.RequestID || x.Generation <= old.Generation || witness.proof(x) == "" {
				t.Fatal("unproven release", k)
			}
			writeReceipt(t, lb, x, "Released", x.Spec.RequestID, x.Generation)
			eventually(t, "finalized", func() bool {
				var next VIPReservationClaim
				err := c.Get(ctx, client.ObjectKeyFromObject(x), &next)
				// A replacement Reserve can appear between two GETs. Its
				// protection and Service identity are checked again by grant.
				return errors.IsNotFound(err) || switching && err == nil && next.UID != x.UID && next.Spec.Intent == "Reserve"
			})
			delete(live, k)
			delete(saved, k)
		}
	}
	active := func() {
		t.Helper()
		eventually(t, "dual endpoint set", func() bool {
			if c.Get(ctx, key, a) != nil || a.Status.ObservedGeneration != a.Generation || len(a.Status.Mappings) != len(saved) {
				return false
			}
			for _, m := range a.Status.Mappings {
				if len(m.Endpoints) != 1 || m.Endpoints[0].Applied != "True" || m.Endpoints[0].RuntimeVerified != "True" || m.Endpoints[0].Eligible != "True" || m.Endpoints[0].ConfigSynced != "True" {
					return false
				}
			}
			return true
		})
		o, err := observer.Observe(ctx)
		must(t, err)
		if o.Revision == nil || !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != len(saved) {
			t.Fatal("incomplete device view")
		}
		device := map[string]gateway.Declaration{}
		for _, d := range o.Mappings {
			device[d.Mapping.MappingID] = d
		}
		var journal core.Secret
		must(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: prefix + string(a.UID)}, &journal))
		seen := map[dualKey]bool{}
		for _, m := range a.Status.Mappings {
			k := dualKey{m.Family, m.Protocol}
			ep := m.Endpoints[0]
			mode, source, external := "DNAT", "Static", wan[k.family]
			if k.family == "IPv6" && g.Spec.IPv6.Rules[0].Mode == "Firewall" {
				mode, source, external = "Firewall", "Direct", v6
			}
			if seen[k] || saved[k] == nil || m.TargetAddress != vip[k.family] || ep.Address != external || m.Mode != mode || (m.Group == "") != (mode == "Firewall") || m.TargetPort != 56301 || m.ExternalPort != 56301 || m.MappingID == "" || ep.LastAppliedAt == "" {
				t.Fatal("unexpected result", k)
			}
			seen[k] = true
			d := device[m.MappingID]
			item := d.Mapping
			if !gateway.ValidVersion(m.MappingVersion) || !gateway.ValidVersion(ep.EndpointVersion) ||
				d.Phase != "Active" || d.MappingVersion != m.MappingVersion || item.Interface != "wan" ||
				item.Family != m.Family || item.Protocol != m.Protocol || item.Mode != mode || item.AddressType != source ||
				item.ExternalAddress != external || item.TargetAddress != vip[k.family] || item.ExternalPort != 56301 || item.TargetPort != 56301 ||
				len(d.Endpoints) != 1 || d.Endpoints[0].Address != ep.Address || d.Endpoints[0].EndpointVersion != ep.EndpointVersion ||
				d.Endpoints[0].Runtime.Result != "Match" || d.Endpoints[0].Commit.Result != "Succeeded" {
				t.Fatal("device and status disagree", k)
			}
			x := claim(k, "Reserve")
			if x.UID != saved[k].UID || !x.Spec.equal(saved[k].Spec) || !claimConfirmed(x, "Reserved") {
				t.Fatal("protection changed", k)
			}
			if old, ok := live[k]; ok && (m.MappingID != old.MappingID || m.MappingVersion != old.MappingVersion || ep.EndpointVersion != old.Endpoints[0].EndpointVersion || ep.LastAppliedAt != old.Endpoints[0].LastAppliedAt) {
				t.Fatal("survivor changed", k)
			}
			witness.expect(pairEndpoint{id: m.MappingID, version: m.MappingVersion, base: d.BaseRevision, claim: *x, secret: client.ObjectKeyFromObject(&journal), journalUID: string(journal.UID)})
			live[k] = m
		}
	}
	t4, u4, t6, u6 := dualKey{"IPv4", "TCP"}, dualKey{"IPv4", "UDP"}, dualKey{"IPv6", "TCP"}, dualKey{"IPv6", "UDP"}
	grant(t4, u4, t6, u6)
	active()
	mode := func(next string) {
		eventually(t, "switch IPv6 to "+next, func() bool {
			must(t, c.Get(ctx, client.ObjectKey{Name: g.Name}, g))
			g.Spec.IPv6.Rules[0].Mode = next
			err := c.Update(ctx, g)
			if errors.IsConflict(err) {
				return false
			}
			must(t, err)
			return true
		})
	}
	initial := live[u6]
	if facts != nil {
		before := saved[u6].UID
		switching = true
		mode("Firewall")
		release(t6, u6)
		facts("direct6")
		grant(t6, u6)
		active()
		if live[u6].MappingID == initial.MappingID || saved[u6].UID == before || operations.Load() != 8 {
			t.Fatal("Direct inherited the previous DNAT identity or Claim")
		}
	}
	expected := writes.Load() + 1
	old := live[u6]
	oldUID := saved[u6].UID
	lose.Store(true)
	if facts == nil {
		change(group("IPv4"), group("IPv6", "TCP"))
	} else {
		facts("up")
		mode("DNAT")
	}
	eventually(t, "lost delete", func() bool {
		return offline.Load() && blocked.Load() > 0 && writes.Load() == expected && c.Get(ctx, client.ObjectKey{Name: g.Name}, g) == nil && g.Status.PendingRound == "" && time.Until(until(g.Status.AllUntil)) > 300*time.Millisecond
	})
	stop()
	receipt := <-lost
	lostKeys := []dualKey{u6}
	if facts != nil {
		lostKeys = append(lostKeys, t6)
	}
	if len(receipt.Results) != len(lostKeys) || len(receipt.Risks) != 0 || receipt.Revision == nil {
		t.Fatal("missing delete receipt")
	}
	for _, k := range lostKeys {
		id := live[k].MappingID
		i := slices.IndexFunc(receipt.Results, func(r gateway.Result) bool { return r.MappingID == id })
		if i < 0 {
			t.Fatal("lost withdrawal not in same batch", k)
		}
		deleted := receipt.Results[i]
		if deleted.Operation != "Delete" || deleted.MappingVersion == nil || *deleted.MappingVersion != live[k].MappingVersion || deleted.Outcome != "Deleted" || !slices.Contains(deleted.Effects, "WithdrawalVerified") {
			t.Fatal("lost reply did not confirm IPv6 withdrawal", k)
		}
	}
	before := blocked.Load()
	start()
	eventually(t, "offline restart", func() bool { return blocked.Load() > before })
	var secret core.Secret
	must(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: prefix + string(a.UID)}, &secret))
	j, err := decode(&secret)
	must(t, err)
	for _, k := range lostKeys {
		v := j.Entries[live[k].MappingID]
		held := claim(k, "Reserve")
		if len(j.Entries) != 4 || v == nil || v.Op == nil || v.Op.Kind != "Delete" || !v.Op.Pending || v.Withdrawn ||
			held.UID != saved[k].UID || !held.Spec.equal(saved[k].Spec) || !claimConfirmed(held, "Reserved") || !v.matchesClaim(held) {
			t.Fatal("lost mixed journal or protection", k)
		}
	}
	offline.Store(false)
	wantWrites := int32(12)
	if facts != nil {
		release(t6, u6)
		grant(t6, u6)
		active()
		if saved[u6].UID == oldUID || live[u6].MappingID != initial.MappingID || gateway.Compare(live[u6].MappingVersion, initial.MappingVersion) <= 0 || operations.Load() != 12 {
			t.Fatal("DNAT was not recreated exactly once with new protection")
		}
		wantWrites = 16
		switching = false
	} else {
		release(u6)
		active()
		if operations.Load() != 5 {
			t.Fatal("replayed withdrawal")
		}
		change(group("IPv4"))
		release(t6)
		active()
		change(api.MappingGroup{IPs: []api.Name{"fd92:0::40", "10.92.0.40"}, ServicePorts: &port})
		grant(u6, t6)
		active()
		if saved[u6].UID == oldUID || live[u6].MappingID != old.MappingID || gateway.Compare(live[u6].MappingVersion, old.MappingVersion) <= 0 || gateway.Compare(live[u6].Endpoints[0].EndpointVersion, old.Endpoints[0].EndpointVersion) <= 0 {
			t.Fatal("UDP recreation identity")
		}
	}
	change(group("IPv6"))
	release(t4, u4)
	active()
	must(t, c.Delete(ctx, a))
	release(t6, u6)
	eventually(t, "application and journal removed", func() bool {
		return errors.IsNotFound(c.Get(ctx, key, a)) && errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(&secret), &core.Secret{}))
	})
	o, err := observer.Observe(ctx)
	must(t, err)
	var claims VIPReservationClaimList
	must(t, c.List(ctx, &claims))
	if operations.Load() != wantWrites || writes.Load() >= wantWrites || len(claims.Items) != 0 || len(o.Mappings) != 0 || o.Revision == nil || !clearView(o) || !gatewayProtectionActive(o.Protection) {
		t.Fatal("unexpected residue", writes.Load(), operations.Load())
	}
}
