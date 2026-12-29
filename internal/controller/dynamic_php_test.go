//go:build integration && m4a2

package controller

import (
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

// The management link can fail without stopping the PHP worker. The
// independent observer reads the same SQLite store and simulated PF.
func TestDynamicPHP(t *testing.T) {
	for _, family := range []api.Family{"IPv4", "IPv6"} {
		t.Run(string(family), func(t *testing.T) { runDynamicPHP(t, family) })
	}
}

func runDynamicPHP(t *testing.T, family api.Family) {
	ctx := t.Context()
	mode, vip, cidr := "dynamic4", "10.92.0.40", "10.92.0.40/32"
	if family == "IPv6" {
		mode, vip, cidr = "dynamic6", "fd92::40", "fd92::40/128"
	}
	cfg, c := fixtureAPI(t, "", true, "10.96.0.0/16,fd96::/112")
	cfg.QPS, cfg.Burst = 500, 500
	seedSnapshot(t, c, true)
	installClaimPolicyPatch(t, cfg, c, labConsumerPatch)
	lb := simulatedLB(t, cfg, c)
	manager := fixtureManagerConfig(t, cfg, true)
	peer, event := dualPHP(t, mode)
	side, observerAuth := gatewaytest.TLS(t, peer)
	observer, err := gateway.New(side, observerAuth)
	must(t, err)
	t.Cleanup(observer.Close)
	cap, err := observer.Capabilities(ctx)
	must(t, err)
	if len(cap.Profiles) != 1 || cap.Profiles[0].AddressType != "Dynamic" || cap.Profiles[0].Family != string(family) || cap.Limits.MaxEndpoints != 1 {
		t.Fatal("unexpected dynamic fixture")
	}
	var offline, lose atomic.Bool
	var writes, blocked atomic.Int32
	lost := make(chan gateway.Result, 1)
	lose.Store(family == "IPv6")
	config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			blocked.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == gateway.Root+"apply" {
			writes.Add(1)
			if lose.CompareAndSwap(true, false) {
				rec := httptest.NewRecorder()
				peer.ServeHTTP(rec, r)
				var receipt gateway.Receipt
				if rec.Code != 200 || gateway.Decode(rec.Body.Bytes(), &receipt, false) != nil || len(receipt.Results) != 1 || len(receipt.Risks) > 0 {
					t.Error("expected exactly one clean operation before reply loss")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				offline.Store(true)
				lost <- receipt.Results[0]
				panic(http.ErrAbortHandler)
			}
		}
		peer.ServeHTTP(w, r)
	}))
	witness := releaseWitness{reader: c, observe: observer.Observe, failed: make(chan struct{})}
	manager.Wrap(witness.wrap)
	g := setupDevice(t, c, config, auth)
	g.Spec.CheckInterval = "250ms"
	g.Spec.ExternalIPGroups = []api.ExternalIPGroup{{Name: "public", Family: family, Mode: "Dynamic"}}
	g.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{api.Name(cidr)}
	if family == "IPv6" {
		g.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{Mode: "DNAT", CIDRs: []api.Name{api.Name(cidr)}}}}
	}
	start := func() func() {
		return startLabManager(t, cfg, manager, Options{Namespace: "default", Controller: fixtureController, ClaimAccess: true, writeGateway: g.Name})
	}
	stop := start()
	policy := "defaultFamilies: [" + string(family) + "]\nvipReservation:\n  default: Cooperative\n  deployments:\n    - class: " + fixtureLBClass + "\n      allowedVIPCIDRs: ['" + cidr + "']\n      watchNamespaces: [default]"
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": policy}}))
	class := fixtureLBClass
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "dynamic", Namespace: "default"}, Spec: core.ServiceSpec{
		Type: "LoadBalancer", LoadBalancerClass: &class, ExternalTrafficPolicy: "Local", IPFamilies: []core.IPFamily{core.IPFamily(family)},
		Ports: []core.ServicePort{{Protocol: "TCP", Port: 56301}},
	}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: vip}}
	must(t, c.Status().Update(ctx, svc))
	checkPairAdmission(t, manager, c, svc)
	must(t, c.Create(ctx, g))
	eventually(t, "discovery before mapping", func() bool {
		return c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil && hasNATFinalizer(g) && g.Status.ConfirmationID != "" && len(g.Status.Interfaces) == 1 && !g.Status.Interfaces[0].Stale
	})
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm", Namespace: "default"},
		Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
	port := intstr.FromInt(56301)
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "dynamic", Namespace: "default"}, Spec: api.NATMappingSpec{
		Gateway: "edge", ServiceRef: api.ServiceReference{Name: "dynamic"}, Mappings: []api.MappingGroup{{ServicePorts: &port}},
	}}
	must(t, c.Create(ctx, a))
	key := client.ObjectKeyFromObject(a)
	secret := client.ObjectKey{Namespace: key.Namespace, Name: prefix + string(a.UID)}
	claim := func(intent string) *VIPReservationClaim {
		t.Helper()
		var list VIPReservationClaimList
		eventually(t, "dynamic Claim "+intent, func() bool {
			must(t, c.List(ctx, &list))
			return len(list.Items) == 1 && list.Items[0].Spec.Intent == intent && hasNATFinalizer(&list.Items[0])
		})
		x := &list.Items[0]
		if x.Spec.ServiceRef == nil || x.Spec.ServiceRef.UID != string(svc.UID) || x.Spec.VIP != vip || x.Spec.ServicePort != 56301 || x.Spec.Protocol != "TCP" {
			t.Fatal("wrong protected target")
		}
		return x
	}
	reserved := claim("Reserve")
	seedProtection(t, lb, reserved)
	before := reserved.DeepCopy()
	delete(reserved.Annotations, unstarted)
	must(t, lb.Patch(ctx, reserved, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})))
	empty, err := observer.Observe(ctx)
	must(t, err)
	if writes.Load() != 0 || !clearView(empty) || len(empty.Mappings) != 0 || len(empty.Risks) != 0 {
		t.Fatal("declaration attempted before Reserved")
	}
	writeReceipt(t, lb, reserved, "Reserved", reserved.Spec.RequestID, reserved.Generation)
	held := func() {
		t.Helper()
		x := claim("Reserve")
		if x.UID != reserved.UID || !x.Spec.Equal(reserved.Spec) || !claimConfirmed(x, "Reserved") {
			t.Fatal("address change or outage replaced protection")
		}
	}
	var journal core.Secret
	lostResult := func(op, outcome string) gateway.Result {
		t.Helper()
		eventually(t, "dropped "+op+" reply", func() bool {
			return offline.Load() && len(lost) == 1 && c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil && g.Status.PendingRound == ""
		})
		item := <-lost
		if item.Operation != op || item.Outcome != outcome || item.MappingVersion == nil {
			t.Fatal("unexpected lost receipt", item.Operation, item.Outcome)
		}
		must(t, c.Get(ctx, secret, &journal))
		rec, err := decode(&journal)
		must(t, err)
		v := rec.Entries[item.MappingID]
		if v == nil || !v.matchesClaim(reserved) || v.Op == nil || v.Op.Kind != op || !v.Op.Pending || v.Withdrawn {
			t.Fatal("lost reply no longer protected by the original pending intent", op)
		}
		held()
		return item
	}
	var first gateway.Declaration
	var revision string
	const a4, a6, b6 = "10.40.0.2", "2600:1234::2", "2600:1234::3"
	read := func(step string) gateway.Observation {
		t.Helper()
		event(step)
		o, err := observer.Observe(ctx)
		must(t, err)
		if o.Revision == nil || gateway.Compare(*o.Revision, revision) < 0 || !clearView(o) || len(o.Risks) != 0 || !gatewayProtectionActive(o.Protection) {
			t.Fatal("incomplete read", step)
		}
		revision = *o.Revision
		return o
	}
	check := func(step, reason string, addresses ...string) map[string]gateway.Endpoint {
		t.Helper()
		eventually(t, "first Create", func() bool { return writes.Load() > 0 })
		o := read(step)
		if len(o.Mappings) != 1 {
			t.Fatal("expected a single dynamic declaration", step)
		}
		d := o.Mappings[0]
		if first.MappingVersion == "" {
			first = d
		}
		if d.Mapping != first.Mapping || d.BaseRevision != first.BaseRevision || d.MappingVersion != first.MappingVersion ||
			d.Phase != "Active" || d.Mapping.AddressType != "Dynamic" || d.Mapping.ExternalAddress != "" || d.Mapping.TargetAddress != vip ||
			len(d.Endpoints) != len(addresses) || writes.Load() != 1 {
			t.Fatalf("%s ownership, endpoint count or repeated Create: %s %d %v %d", step, d.Phase, len(d.Endpoints), d.Reasons, writes.Load())
		}
		eps := map[string]gateway.Endpoint{}
		for _, ep := range d.Endpoints {
			if _, duplicate := eps[ep.Address]; duplicate || !slices.Contains(addresses, ep.Address) || ep.Runtime.Result != "Match" || ep.Commit.Result != "Succeeded" || ep.Commit.AppliedAt == nil {
				t.Fatal("missing independent applied and running evidence", step)
			}
			eps[ep.Address] = ep
		}
		if reason != "" && !slices.Contains(d.Reasons, reason) && !slices.ContainsFunc(d.Waiting, func(w gateway.Waiting) bool { return w.Reason == reason }) {
			t.Fatal("missing expected device reason", step, reason, d.Reasons, d.Waiting)
		}
		if reason == "CapacityExceeded" && !slices.Equal(d.Waiting, []gateway.Waiting{{Address: b6, Reason: reason}}) ||
			len(eps) == 0 && len(d.Waiting) != 0 || reason == "" && (len(d.Waiting) != 0 || len(d.Reasons) != 0) {
			t.Fatal("unexpected device reasons or waiting set", step, d.Reasons, d.Waiting)
		}
		t.Logf("event=%q revision=%s mappingVersion=%s endpointVersions=[%s,%s,%s] waiting=%d reasons=%v", step, *o.Revision, d.MappingVersion, eps[a4].EndpointVersion, eps[a6].EndpointVersion, eps[b6].EndpointVersion, len(d.Waiting), d.Reasons)
		held()
		if offline.Load() {
			return eps
		}
		waiting := len(d.Waiting)
		state := "Ready"
		if len(eps) == 0 {
			state, waiting = "Pending", max(1, waiting)
		} else if waiting != 0 {
			state = "PartialSuccess"
		}
		eventually(t, "dynamic projection "+step, func() bool {
			must(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
			if g.Status.Revision != revision || g.Status.ObservedGeneration != g.Generation {
				return false
			}
			must(t, c.Get(ctx, key, a))
			s := a.Status.Summary
			if a.Status.ObservedGeneration != a.Generation || s == nil || s.State != state || s.Confirmed != int64(len(eps)) || s.Attempted != s.Confirmed || s.Waiting != int64(waiting) ||
				len(a.Status.Mappings) != 1 || len(a.Status.Decisions) != 1 || a.Status.Decisions[0].ClaimState != "Reserved" {
				return false
			}
			m := a.Status.Mappings[0]
			// A stabilizing neighbour can be reported only as a declaration
			// reason. Never manufacture an application row from interfaces.
			if m.MappingID != d.Mapping.MappingID || m.MappingVersion != d.MappingVersion || m.ExternalAddress != "" || m.ConfigSynced != "True" ||
				len(m.Endpoints) != len(eps) || len(m.Waiting) != len(d.Waiting) ||
				(len(eps) == 0 || len(d.Waiting) > 0) && m.Reason != reason {
				return false
			}
			for ip, v := range eps {
				if !slices.ContainsFunc(m.Endpoints, func(ep api.EndpointResult) bool {
					return ep.Address == ip && v.EndpointVersion == ep.EndpointVersion && stamp(*v.Commit.AppliedAt) == ep.LastAppliedAt &&
						ep.RuntimeVerified == "True" && ep.Applied == "True"
				}) {
					return false
				}
			}
			for _, w := range d.Waiting {
				if !slices.Contains(m.Waiting, api.WaitingEntry{Address: w.Address, Reason: w.Reason}) {
					return false
				}
			}
			return true
		})
		uid := journal.UID
		must(t, c.Get(ctx, secret, &journal))
		rec, err := decode(&journal)
		must(t, err)
		v := rec.Entries[d.Mapping.MappingID]
		if uid != "" && uid != journal.UID || rec.Format != journalFormat || len(rec.Entries) != 1 || v == nil || !v.matchesClaim(reserved) ||
			v.Version != d.MappingVersion || v.Base != d.BaseRevision || v.Op == nil || v.Op.Pending || v.Withdrawn || v.Cleaning || len(v.History) != len(eps) {
			t.Fatal("unreconciled journal", step)
		}
		for ip, ep := range eps {
			found := false
			for _, h := range v.History {
				if h.Address.String() == ip && h.EndpointVersion == ep.EndpointVersion && h.AppliedAt.Equal(*ep.Commit.AppliedAt) {
					found = true
				}
			}
			if !found {
				t.Fatal("journal lost per-address commit evidence", step)
			}
		}
		return eps
	}
	if family == "IPv4" {
		eventually(t, "first logical acceptance", func() bool {
			return c.Get(ctx, key, a) == nil && a.Status.Summary != nil && a.Status.Summary.Confirmed == 1
		})
		old := check("", "", a4)[a4]
		check("ambiguous", "AddressAmbiguous")
		check("unique", "Stabilizing")
		check("early", "Stabilizing")
		next := check("reopen", "", a4)[a4]
		if gateway.Compare(next.EndpointVersion, old.EndpointVersion) <= 0 || !next.Commit.AppliedAt.After(*old.Commit.AppliedAt) {
			t.Fatal("ambiguity recovery reused old evidence")
		}
		check("exit", "WaitingForAddress")
		returned := check("return", "", a4)[a4]
		if gateway.Compare(returned.EndpointVersion, next.EndpointVersion) <= 0 || !returned.Commit.AppliedAt.After(*next.Commit.AppliedAt) {
			t.Fatal("same-address recovery after withdrawal reused old evidence")
		}
		lose.Store(true)
	} else {
		item := lostResult("Create", "Accepted")
		// Stop between rounds. Interrupting a newly started probe tests the
		// unverified-round isolation path instead of lost-reply recovery.
		eventually(t, "offline backoff recorded before restart", func() bool {
			return blocked.Load() > 0 && c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil &&
				g.Status.PendingRound == "" && time.Until(until(g.Status.AllUntil)) > 300*time.Millisecond
		})
		stop()
		must(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
		if g.Status.PendingRound != "" {
			t.Fatal("manager stopped with a new probe in progress")
		}
		stoppedAt := blocked.Load()
		check("", "WaitingForAddress")
		if item.MappingID != first.Mapping.MappingID || *item.MappingVersion != first.MappingVersion {
			t.Fatal("lost Create acceptance mismatch")
		}
		start()
		eventually(t, "offline manager restart", func() bool { return blocked.Load() > stoppedAt })
		offline.Store(false)
		check("", "WaitingForAddress")
		offline.Store(true)
		count := blocked.Load()
		eventually(t, "link disconnected", func() bool { return blocked.Load() > count })
		check("first", "Stabilizing")
		old := check("stable", "", a6)[a6]
		offline.Store(false)
		check("stable", "", a6)
		check("second", "Stabilizing", a6)
		check("limited", "CapacityExceeded", a6)
		both := check("expand", "", a6, b6)
		keep := check("exit", "", b6)
		returned := check("return", "", a6, b6)
		now := check("reopen", "", a6, b6)
		narrowed := check("narrow", "", b6)
		if gateway.Compare(returned[a6].EndpointVersion, old.EndpointVersion) <= 0 || !returned[a6].Commit.AppliedAt.After(*old.Commit.AppliedAt) {
			t.Fatal("same-address recovery after withdrawal reused old evidence")
		}
		for _, pair := range [][2]gateway.Endpoint{
			{old, both[a6]}, {returned[a6], now[a6]},
			{both[b6], keep[b6]}, {both[b6], returned[b6]}, {both[b6], now[b6]}, {both[b6], narrowed[b6]},
		} {
			if pair[0].EndpointVersion != pair[1].EndpointVersion || !pair[0].Commit.AppliedAt.Equal(*pair[1].Commit.AppliedAt) {
				t.Fatal("surviving address replaced", pair[0].Address)
			}
		}
	}
	witness.expect(pairEndpoint{id: first.Mapping.MappingID, version: first.MappingVersion, base: first.BaseRevision,
		claim: *reserved, secret: secret, journalUID: string(journal.UID)})
	must(t, c.Delete(ctx, a))
	if family == "IPv4" {
		item := lostResult("Delete", "Deleted")
		if item.MappingID != first.Mapping.MappingID || *item.MappingVersion != first.MappingVersion || len(read("late").Mappings) != 0 {
			t.Fatal("late worker reopened deleted declaration")
		}
		offline.Store(false)
	}
	released := claim("Release")
	if released.UID != reserved.UID || released.Generation <= reserved.Generation || witness.proof(released) == "" || writes.Load() != 2 {
		t.Fatal("unproven final release or repeated write")
	}
	writeReceipt(t, lb, released, "Released", released.Spec.RequestID, released.Generation)
	eventually(t, "final release", func() bool {
		var list VIPReservationClaimList
		must(t, c.List(ctx, &list))
		return len(list.Items) == 0 && errors.IsNotFound(c.Get(ctx, key, a)) && errors.IsNotFound(c.Get(ctx, secret, &journal))
	})
}
