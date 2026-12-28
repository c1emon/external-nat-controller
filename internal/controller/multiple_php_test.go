//go:build integration && m4a2

package controller

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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

// Inspect the real, unordered Apply receipts. A later endpoint version must
// belong to a separate rebind after Delete, without a second Create.
func multiplePHP(t *testing.T) (gateway.Config, gateway.Credentials, func() []gateway.Receipt) {
	t.Helper()
	peer, _ := dualPHP(t, "multiple")
	var mu sync.Mutex
	var writes []gateway.Receipt
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		peer.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		// Keep the 4i shrink diagnostics in the test log. Include independent
		// observer reads, without dumping wire bodies or claimant identities.
		switch strings.TrimPrefix(r.URL.Path, gateway.Root) {
		case "capabilities":
			var out gateway.Capabilities
			if gateway.Decode(body, &out, false) == nil && out.Revision != nil {
				t.Logf("capabilities revision=%s", *out.Revision)
			}
		case "status":
			var out gateway.Status
			if gateway.Decode(body, &out, false) == nil && out.Revision != nil {
				t.Logf("status revision=%s health=%s protected=%t", *out.Revision, out.Health, gatewayProtectionActive(out.Protection))
			}
		case "observe":
			var out gateway.Observation
			if gateway.Decode(body, &out, false) == nil && out.Revision != nil {
				scope := out.Coverage
				t.Logf("observe revision=%s declarations=%t runtime=%t risks=%t protected=%t mappings=%d unresolved=%d",
					*out.Revision, scope.Declarations, scope.Runtime, scope.Risks, gatewayProtectionActive(out.Protection), len(out.Mappings), len(out.Risks))
			}
		case "apply":
			var out gateway.Receipt
			if rec.Code != http.StatusOK || gateway.Decode(body, &out, false) != nil || out.Revision == nil || len(out.Risks) != 0 {
				t.Error("missing clean Apply receipt")
				break
			}
			t.Logf("apply revision=%s operations=%d", *out.Revision, len(out.Results))
			mu.Lock()
			writes = append(writes, out)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", rec.Header().Get("Content-Type"))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	}))
	return cfg, auth, func() []gateway.Receipt {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}
}

// TestMultipleEntriesPHP uses an isolated API server, a simulated LB and the
// plugin's SQLite and execution paths with simulated qualification and PF.
func TestMultipleEntriesPHP(t *testing.T) {
	ctx := t.Context()
	cfg, c := localAPIAt(t, "", true)
	cfg.QPS, cfg.Burst = 500, 500
	seedSnapshot(t, c, true)
	installClaimPolicyPatch(t, cfg, c, labConsumerPatch)
	lb := simulatedLB(t, cfg, c)
	manager := fixtureManagerConfig(t, cfg, true)
	config, auth, receipts := multiplePHP(t)
	observer, err := gateway.New(config, auth)
	must(t, err)
	t.Cleanup(observer.Close)
	cap, err := observer.Capabilities(ctx)
	must(t, err)
	if cap.Compatibility != "Full" || cap.Limits.MaxMappings != 3 || cap.Limits.MaxEndpoints != 2 ||
		len(cap.Profiles) != 1 || !slices.Equal(cap.Profiles[0].MultipleExternalEntries, []string{"Combined"}) {
		t.Fatal("unexpected multiple-entry fixture")
	}
	witness := releaseWitness{reader: c, observe: observer.Observe, failed: make(chan struct{})}
	manager.Wrap(witness.wrap)
	g := setupDevice(t, c, config, auth)
	g.Spec.ExternalIPGroups[0].Addresses = []api.Name{"10.40.0.2", "10.40.0.3"}
	g.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"10.92.0.40/32"}
	startLabManager(t, cfg, manager, Options{Namespace: "default", Controller: fixtureController, ClaimAccess: true, writeGateway: g.Name})
	policy := strings.Replace(fixturePolicy("Cooperative"), "192.0.2.0/24", "10.92.0.40/32", 1)
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": policy}}))
	class := fixtureLBClass
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "shared", Namespace: "default"}, Spec: core.ServiceSpec{
		Type: "LoadBalancer", LoadBalancerClass: &class, ExternalTrafficPolicy: "Local", Ports: []core.ServicePort{{Port: 56301, Protocol: "TCP"}},
	}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "10.92.0.40"}}
	must(t, c.Status().Update(ctx, svc))
	checkPairAdmission(t, manager, c, svc)
	must(t, c.Create(ctx, g))
	eventually(t, "gateway confirmation", func() bool {
		return c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil && g.Status.ConfirmationID != "" && hasNATFinalizer(g)
	})
	must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm", Namespace: "default"},
		Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
	ports, external := intstr.FromString("56301,56301"), intstr.FromString("56301-56302")
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "shared", Namespace: "default"}, Spec: api.NATMappingSpec{
		Gateway: "edge", ServiceRef: api.ServiceReference{Name: "shared"}, Mappings: []api.MappingGroup{{ServicePorts: &ports, ExternalPorts: &external}},
	}}
	must(t, c.Create(ctx, a))
	key := client.ObjectKeyFromObject(a)
	journalKey := client.ObjectKey{Namespace: key.Namespace, Name: prefix + string(a.UID)}
	claim := func(intent string) *VIPReservationClaim {
		t.Helper()
		var list VIPReservationClaimList
		eventually(t, "single shared "+intent, func() bool {
			must(t, c.List(ctx, &list))
			return len(list.Items) == 1 && list.Items[0].Spec.Intent == intent && hasNATFinalizer(&list.Items[0])
		})
		x := &list.Items[0]
		if x.Spec.ServiceRef == nil || x.Spec.ServiceRef.UID != string(svc.UID) || x.Spec.VIP != "10.92.0.40" ||
			x.Spec.Protocol != "TCP" || x.Spec.ServicePort != 56301 {
			t.Fatal("wrong shared Claim")
		}
		return x
	}
	reserved := claim("Reserve")
	seedProtection(t, lb, reserved)
	before := reserved.DeepCopy()
	delete(reserved.Annotations, unstarted)
	must(t, lb.Patch(ctx, reserved, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})))
	writeReceipt(t, lb, reserved, "Reserved", reserved.Spec.RequestID, reserved.Generation)

	eventually(t, "four candidates in a single Apply", func() bool { return len(receipts()) > 0 })
	first := slices.Clone(receipts()[0].Results)
	if len(first) != 4 {
		t.Fatalf("first Apply carried %d operations, want four", len(first))
	}
	slices.SortFunc(first, func(a, b gateway.Result) int { return strings.Compare(a.MappingID, b.MappingID) })
	accepted := map[string]string{}
	for i, item := range first {
		if item.Operation != "Create" || slices.Contains(item.Effects, "OpeningStarted") != (i < 2) ||
			i < 2 && item.Reason != nil || i >= 2 && (item.Reason == nil || *item.Reason != "CapacityExceeded") {
			t.Fatal("wrong endpoint allocation at position", i)
		}
		if i < 3 {
			if item.Outcome != "Accepted" || item.MappingVersion == nil {
				t.Fatal("missing logical admission at position", i)
			}
			accepted[item.MappingID] = *item.MappingVersion
		} else if item.Outcome != "Rejected" || item.MappingVersion != nil || len(item.Effects) != 0 {
			t.Fatal("logical overflow acquired a declaration")
		}
	}
	waitID := first[2].MappingID
	var journal core.Secret
	previous := map[string]gateway.Declaration{}
	check := func(active int, waiting bool) {
		t.Helper()
		lastReason := ""
		eventually(t, "status after allocation", func() bool {
			must(t, c.Get(ctx, key, a))
			for _, decision := range a.Status.Decisions {
				switch decision.Reason {
				case "ProtectionUnknown", "GatewayUnknown", "GatewayHealthUnknown", "GatewayHealthDegraded":
					if decision.Reason != lastReason {
						lastReason = decision.Reason
						t.Logf("target=%d observed interim reason=%s", active, lastReason)
					}
				}
			}
			if a.Status.ObservedGeneration != a.Generation || len(a.Status.Mappings) != len(accepted) {
				return false
			}
			s := a.Status.Summary
			if s == nil || s.Confirmed != int64(active) || s.Attempted != s.Confirmed ||
				waiting && (s.State != "PartialSuccess" || s.Waiting != 1) ||
				!waiting && (s.State != "Ready" || s.Waiting != 0) {
				return false
			}
			for _, m := range a.Status.Mappings {
				if accepted[m.MappingID] == "" || m.MappingVersion != accepted[m.MappingID] || m.ConfigSynced != "True" {
					return false
				}
				if waiting && m.MappingID == waitID {
					if len(m.Endpoints) != 0 || !slices.Equal(m.Waiting, []api.WaitingEntry{{Address: m.ExternalAddress, Reason: "CapacityExceeded"}}) {
						return false
					}
				} else if len(m.Waiting) != 0 || len(m.Endpoints) != 1 || m.Endpoints[0].Applied != "True" || m.Endpoints[0].RuntimeVerified != "True" {
					return false
				}
			}
			return true
		})
		x := claim("Reserve")
		if x.UID != reserved.UID || !x.Spec.equal(reserved.Spec) || !claimConfirmed(x, "Reserved") {
			t.Fatal("shared protection changed")
		}
		for _, d := range a.Status.Decisions {
			if d.ClaimName != x.Name || d.ClaimState != "Reserved" {
				t.Fatal("status lost the shared Claim")
			}
		}
		priorUID := journal.UID
		must(t, c.Get(ctx, journalKey, &journal))
		if priorUID != "" && journal.UID != priorUID {
			t.Fatal("replaced the shared journal")
		}
		record, err := decode(&journal)
		must(t, err)
		o, err := observer.Observe(ctx)
		must(t, err)
		if o.Revision == nil || !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != len(accepted) {
			t.Fatal("incomplete device view")
		}
		t.Logf("settled revision=%s target=%d state=%s", *o.Revision, active, a.Status.Summary.State)
		live := 0
		for _, d := range o.Mappings {
			m := d.Mapping
			id := m.MappingID
			v := record.Entries[id]
			if d.Phase != "Active" || accepted[id] != d.MappingVersion || v == nil || !v.matchesClaim(x) || v.Version != d.MappingVersion ||
				v.Base != d.BaseRevision || m.Family != "IPv4" || m.Protocol != "TCP" || m.Mode != "DNAT" || m.AddressType != "Static" ||
				m.TargetAddress != x.Spec.VIP || m.TargetPort != 56301 || m.ExternalPort < 56301 || m.ExternalPort > 56302 ||
				!slices.Contains(g.Spec.ExternalIPGroups[0].Addresses, api.Name(m.ExternalAddress)) {
				t.Fatal("declaration, Claim or journal mismatch")
			}
			i := slices.IndexFunc(a.Status.Mappings, func(s api.MappingResult) bool { return s.MappingID == id })
			if i < 0 || a.Status.Mappings[i].ExternalPort != int32(m.ExternalPort) || a.Status.Mappings[i].ExternalAddress != m.ExternalAddress {
				t.Fatal("status lost an admitted mapping")
			}
			old := previous[id]
			if waiting && id == waitID {
				if len(d.Endpoints) != 0 || !slices.Equal(d.Waiting, []gateway.Waiting{{Address: m.ExternalAddress, Reason: "CapacityExceeded"}}) {
					t.Fatal("expected an unattempted static endpoint")
				}
			} else {
				live++
				ep := a.Status.Mappings[i].Endpoints[0]
				if len(d.Waiting) != 0 || len(d.Endpoints) != 1 || d.Endpoints[0].EndpointVersion != ep.EndpointVersion ||
					ep.Address != m.ExternalAddress || d.Endpoints[0].Runtime.Result != "Match" || d.Endpoints[0].Commit.Result != "Succeeded" ||
					d.Endpoints[0].Commit.AppliedAt == nil || stamp(*d.Endpoints[0].Commit.AppliedAt) != ep.LastAppliedAt {
					t.Fatal("status and device endpoint disagree")
				}
				if len(old.Endpoints) != 0 && (old.Endpoints[0].EndpointVersion != ep.EndpointVersion || stamp(*old.Endpoints[0].Commit.AppliedAt) != ep.LastAppliedAt) {
					t.Fatal("surviving endpoint was replaced")
				}
			}
			if old.MappingVersion != "" && old.BaseRevision != d.BaseRevision {
				t.Fatal("surviving declaration was replaced")
			}
			previous[id] = d
		}
		if live != active {
			t.Fatal("wrong number of live endpoints")
		}
	}
	check(2, true)
	var rejected api.Decision
	cells := map[string][]int32{}
	for _, d := range a.Status.Decisions {
		cells[d.ExternalAddress] = append(cells[d.ExternalAddress], d.ExternalPort)
		if d.MappingID == first[3].MappingID {
			rejected = d
		}
	}
	if len(a.Status.Decisions) != 4 || rejected.Reason != "CapacityExceeded" || rejected.Eligible != "False" {
		t.Fatal("missing the logical rejection")
	}
	for _, address := range g.Spec.ExternalIPGroups[0].Addresses {
		row := cells[string(address)]
		slices.Sort(row)
		if !slices.Equal(row, []int32{56301, 56302}) {
			t.Fatal("missing an address/port combination")
		}
	}

	// IDs depend on resource UIDs. Shrink the dimension that separates the
	// waiting and rejected cells, dropping the rejection and one live peer.
	deleted := func(id string, count int) string {
		t.Helper()
		all := receipts()
		last := all[len(all)-1]
		if len(all) != count || len(last.Results) != 1 || last.Results[0].MappingID != id ||
			last.Results[0].Outcome != "Deleted" || last.Results[0].Operation != "Delete" {
			t.Fatal("expected an independent Delete only")
		}
		return *last.Revision
	}
	wait := previous[waitID].Mapping
	byPort := int32(wait.ExternalPort) != rejected.ExternalPort
	for _, port := range []bool{byPort, !byPort} {
		var removed string
		for id := range accepted {
			m := previous[id].Mapping
			if port && m.ExternalPort != wait.ExternalPort || !port && m.ExternalAddress != wait.ExternalAddress {
				removed = id
				delete(accepted, id)
			}
		}
		eventually(t, "shrink shared entries", func() bool {
			var err error
			if port {
				must(t, c.Get(ctx, key, a))
				target, ingress := intstr.FromInt(56301), intstr.FromInt(int(wait.ExternalPort))
				a.Spec.Mappings[0].ServicePorts, a.Spec.Mappings[0].ExternalPorts = &target, &ingress
				err = c.Update(ctx, a)
			} else {
				must(t, c.Get(ctx, client.ObjectKeyFromObject(g), g))
				g.Spec.ExternalIPGroups[0].Addresses = []api.Name{api.Name(wait.ExternalAddress)}
				err = c.Update(ctx, g)
			}
			if errors.IsConflict(err) {
				return false
			}
			must(t, err)
			return true
		})
		check(len(accepted), false)
		revision := deleted(removed, 4-len(accepted))
		if len(accepted) == 2 && gateway.Compare(previous[waitID].Endpoints[0].EndpointVersion, revision) <= 0 {
			t.Fatal("waiting entry did not open under a later revision")
		}
	}

	last := previous[waitID]
	witness.expect(pairEndpoint{id: waitID, version: last.MappingVersion, base: last.BaseRevision,
		claim: *reserved, secret: journalKey, journalUID: string(journal.UID)})
	must(t, c.Delete(ctx, a))
	released := claim("Release")
	deleted(waitID, 4)
	if released.UID != reserved.UID || released.Generation <= reserved.Generation || witness.proof(released) == "" {
		t.Fatal("missing final withdrawal evidence")
	}
	writeReceipt(t, lb, released, "Released", released.Spec.RequestID, released.Generation)
	eventually(t, "finalized after Released", func() bool {
		var claims VIPReservationClaimList
		must(t, c.List(ctx, &claims))
		return len(claims.Items) == 0 && errors.IsNotFound(c.Get(ctx, key, a)) && errors.IsNotFound(c.Get(ctx, journalKey, &journal))
	})
}
