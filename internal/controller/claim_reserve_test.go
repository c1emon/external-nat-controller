//go:build integration

package controller

import (
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestClaimReserveIdentity(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	e = withTestWriter(e, e.Writer)
	ctx := t.Context()
	v := db[string(a.UID)].Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	x.Status = VIPReservationClaimStatus{Result: "Reserved", Reason: "Active", RequestID: v.RequestID, ObservedGeneration: x.Generation}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	if !e.canUseReservation(ctx, v) {
		t.Fatal("valid receipt rejected")
	}
	reader := e.Reader
	for name, change := range map[string]func(*VIPReservationClaim){
		"API unavailable":   nil,
		"claim UID":         func(c *VIPReservationClaim) { c.UID = "replacement" },
		"requester":         func(c *VIPReservationClaim) { c.Spec.Requester += "-other" },
		"missing ref":       func(c *VIPReservationClaim) { c.Spec.ServiceRef = nil },
		"namespace":         func(c *VIPReservationClaim) { c.Spec.ServiceRef.Namespace = "other" },
		"name":              func(c *VIPReservationClaim) { c.Spec.ServiceRef.Name = "other" },
		"service UID":       func(c *VIPReservationClaim) { c.Spec.ServiceRef.UID = "replacement" },
		"class":             func(c *VIPReservationClaim) { c.Spec.LoadBalancerClass = "" },
		"VIP":               func(c *VIPReservationClaim) { c.Spec.VIP = "192.0.2.2" },
		"protocol":          func(c *VIPReservationClaim) { c.Spec.Protocol = "UDP" },
		"port":              func(c *VIPReservationClaim) { c.Spec.ServicePort++ },
		"allocation":        func(c *VIPReservationClaim) { c.Spec.RequireAllocated = false },
		"release policy":    func(c *VIPReservationClaim) { c.Spec.ReleasePolicy = "Automatic" },
		"intent":            func(c *VIPReservationClaim) { c.Spec.Intent = "Release" },
		"old receipt":       func(c *VIPReservationClaim) { c.Status.RequestID = "old" },
		"other request":     func(c *VIPReservationClaim) { c.Spec.RequestID, c.Status.RequestID = "other", "other" },
		"other generation":  func(c *VIPReservationClaim) { c.Generation++; c.Status.ObservedGeneration++ },
		"missing finalizer": func(c *VIPReservationClaim) { c.Finalizers = nil },
	} {
		e.Reader = claimReadFault{reader, change}
		if e.canUseReservation(ctx, v) {
			t.Errorf("accepted %s", name)
		}
	}
	e.Reader = reader
}

func TestClaimReserveRenewReceipt(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	id := v.RequestID
	receipt := func(result, reason, request string, generation int64) {
		t.Helper()
		x.Status = VIPReservationClaimStatus{Result: result, Reason: reason, RequestID: request, ObservedGeneration: generation}
		must(t, fixtureAdmin(e).Status().Update(ctx, x))
	}
	for _, reason := range []string{"PreviouslyReserved", "ReserveUnverified", "ReserveHistoryUnknown", "ReleaseInProgress", "Other"} {
		receipt("Unknown", reason, id, x.Generation)
		must(t, e.refreshClaims(ctx, db))
		if e.canUseReservation(ctx, v) || v.Invalidated || v.Cleaning || v.RequestID != id || v.RenewID != "" {
			t.Fatalf("Unknown %s authorized or retired the reservation", reason)
		}
	}
	// A persisted invalidation cannot authorize an update if the live
	// oldObject no longer carries the corresponding Invalidated receipt.
	receipt("Invalidated", "", id, x.Generation)
	must(t, e.refreshClaims(ctx, db))
	v.Withdrawn = true
	must(t, e.persist(ctx, r))
	current := func() bool { return true }
	for _, test := range []struct {
		result, request string
		generation      int64
	}{
		{"Unknown", id, x.Generation},
		{"Reserved", id, x.Generation},
		{"Pending", id, x.Generation},
		{"Rejected", id, x.Generation},
		{"Invalidated", "old", x.Generation},
		{"Invalidated", id, x.Generation + 1},
	} {
		receipt(test.result, "", test.request, test.generation)
		must(t, e.renewClaim(ctx, r, v, current))
		got, err := e.lookupClaim(ctx, p.Candidate)
		must(t, err)
		if got == nil || got.Spec.RequestID != id || v.RequestID != id || v.RenewID != "" || !v.Invalidated {
			t.Fatalf("renewed without exact Invalidated receipt: %+v", test)
		}
	}
	receipt("Invalidated", "", id, x.Generation)
	denied := &deniedClaimUpdates{Writer: e.Writer}
	engine := withTestWriter(e, denied)
	engine.claimSynced.Store(false)
	// Exercise a full handoff decision after withdrawal, while GET is
	// available but the watch is not synchronized.
	must(t, engine.handoffReservation(ctx, db, r, v, gateway.Observation{}, carryRenewal, current))
	if denied.attempts != 0 || v.RenewID != "" {
		t.Fatal("started renewal before watch synchronization")
	}
	engine.claimSynced.Store(true)
	if err := engine.handoffReservation(ctx, db, r, v, gateway.Observation{}, carryRenewal, nil); err != errSync || denied.attempts != 0 || v.RenewID != "" {
		t.Fatal("missing write check must neither start renewal nor imply withdrawal")
	}
	checks := 0
	stale := func() bool { checks++; return checks == 1 }
	if err := engine.handoffReservation(ctx, db, r, v, gateway.Observation{}, carryRenewal, stale); err != errSync || denied.attempts != 0 || v.RenewID == "" {
		t.Fatal("lost renewal intent or dispatched after dependencies changed")
	}
	staged := v.RenewID
	must(t, engine.handoffReservation(ctx, db, r, v, gateway.Observation{}, carryRenewal, current))
	retry := v.RenewID
	if denied.attempts != 1 || retry == "" || retry != staged || !v.Invalidated || v.RequestID != id {
		t.Fatal("lost renewal after rejected update")
	}
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	must(t, e.renewClaim(ctx, r, v, current))
	if v.RequestID != retry || v.RequestID == id || v.Invalidated || e.canUseReservation(ctx, v) {
		t.Fatal("renewal must start a fresh unconfirmed request")
	}
}

func TestClaimReserveOwnerScope(t *testing.T) {
	e, _, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	var src core.ConfigMap
	must(t, e.Client.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: PolicyName}, &src))
	policy := fixturePolicy("Cooperative")
	commit := func(text string) {
		t.Helper()
		src.Data["policy.yaml"] = text
		must(t, e.Client.Update(ctx, &src))
		if !e.sync(ctx, func(Snapshot) bool { return true }).Current {
			t.Fatal("policy was not committed")
		}
	}
	current := func() bool { return true }
	commit(strings.Replace(policy, "[default]", "[other]", 1))
	_ = e.prepareReservation(ctx, db, a, p, current)
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x != nil {
		t.Fatal("created a Claim outside the deployment namespace scope")
	}
	commit(policy)
	must(t, e.prepareReservation(ctx, db, a, p, current))
	x, err = e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	if x == nil {
		t.Fatal("no Claim after fixing the scope")
	}
	v := db[string(a.UID)].Entries[p.Mapping.MappingID]
	x.Status = VIPReservationClaimStatus{RequestID: v.RequestID, ObservedGeneration: x.Generation, Result: "Reserved"}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	if !e.canUseReservation(ctx, v) {
		t.Fatal("valid scoped reservation")
	}
	commit(strings.Replace(policy, "192.0.2.0", "192.0.3.0", 1))
	if e.canUseReservation(ctx, v) {
		t.Fatal("stale owner scope allowed a new mapping")
	}
}

func TestClaimDiagnostics(t *testing.T) {
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	e = withTestWriter(e, e.Writer)
	ctx := t.Context()
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	check := func(records inventory, reason, eligible string) {
		t.Helper()
		s := e.results(ctx, mapping.Request{App: a, Gateway: g}, []mapping.Plan{p}, records, mapping.Facts{}, true)
		if len(s.Decisions) != 1 || s.Decisions[0].Reason != reason || s.Eligible != eligible {
			t.Fatal(reason, s.Decisions)
		}
	}
	check(nil, "ClaimConflict", "Unknown")
	reader := e.Reader
	e.Reader = claimReadFault{reader, nil}
	check(nil, "ClaimUnavailable", "Unknown")
	e.Reader = reader
	for reason, want := range map[string]string{"AllocationMismatch": "ClaimRejectedAllocationMismatch", "not-public": "ClaimRejected"} {
		x.Status = VIPReservationClaimStatus{RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation, Result: "Rejected", Reason: reason}
		must(t, fixtureAdmin(e).Status().Update(ctx, x))
		check(db, want, "False")
	}
}

func TestClaimInvalidationRecovery(t *testing.T) {
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	h := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "other"}, Spec: g.Spec}
	h.Spec.Host = "other.invalid"
	must(t, e.Client.Create(ctx, h))
	must(t, e.mark(ctx, h, true))
	identity(h)
	must(t, e.Client.Status().Update(ctx, h))
	b := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "second", Namespace: a.Namespace}, Spec: a.Spec}
	b.Spec.Gateway = api.Name(h.Name)
	must(t, e.Client.Create(ctx, b))
	must(t, e.start(ctx, b, h, db, 2))

	// The second gateway shares one endpoint and also has its own port
	// on the same VIP. Only the shared request may be invalidated.
	prepare := func(port uint16) *responsibility {
		t.Helper()
		q := p
		q.Owner.MappingUID, q.Owner.GatewayUID, q.Owner.GroupID = string(b.UID), string(h.UID), h.Status.ExternalIPGroups[0].GroupID
		q.Mapping.TargetPort, q.Mapping.ExternalPort = port, port+8000
		m, err := mapping.Identify(q.Owner, q.Mapping)
		must(t, err)
		q.Mapping = m
		must(t, e.prepareReservation(ctx, db, b, q, func() bool { return true }))
		v := db[q.Owner.MappingUID].Entries[m.MappingID]
		if v == nil || v.ReservationUID == "" {
			t.Fatal("missing Claim binding")
		}
		return v
	}
	shared, isolated := prepare(p.Mapping.TargetPort), prepare(p.Mapping.TargetPort+1)
	r := db[string(a.UID)]
	first := r.Entries[p.Mapping.MappingID]
	if !sameReservationIdentity(first, shared) || shared.ReservationUID == isolated.ReservationUID {
		t.Fatal("unexpected endpoint grouping")
	}
	signal := func(v *responsibility, result string) *VIPReservationClaim {
		t.Helper()
		x, err := e.lookupClaim(ctx, v.Candidate)
		must(t, err)
		x.Status = VIPReservationClaimStatus{RequestID: v.RequestID, ObservedGeneration: x.Generation, Result: result}
		must(t, fixtureAdmin(e).Status().Update(ctx, x))
		return x
	}
	signal(isolated, "Reserved")
	signal(shared, "Reserved")
	// Two gateways share one Claim. Only the observation is shared and
	// an attempted takeover never substitutes for a live authorization.
	visits := map[string]int{}
	denied := &deniedClaimUpdates{Writer: e.Writer}
	probe := withTestWriter(e, denied)
	probe.Reader = claimReadFault{e.Reader, func(x *VIPReservationClaim) {
		visits[x.Name]++
		if string(x.UID) == shared.ReservationUID && visits[x.Name] <= 2 {
			x.Annotations[termKey] = "prior"
		}
	}}
	for n := 1; n <= 2; n++ {
		must(t, probe.refreshClaims(ctx, db))
		if visits[endpointName(shared.Candidate)] != n || visits[endpointName(isolated.Candidate)] != n || denied.attempts != n {
			t.Fatal("expected one read per unique endpoint and one takeover attempt per scan", visits, denied.attempts)
		}
	}
	signal(shared, "Unknown")
	if probe.canUseReservation(ctx, first) || visits[endpointName(first.Candidate)] != 3 {
		t.Fatal("a prior scan replaced a live authorization read")
	}
	// Stop immediately after the first bind in refresh. Recovery must
	// propagate the durable observation even if the Claim API is now down.
	must(t, e.bindClaim(ctx, r, first, &claimObservation{claim: signal(first, "Invalidated")}))
	db, err := e.recover(ctx)
	must(t, err)
	if !db[r.AppUID].Entries[first.Mapping.MappingID].Invalidated || db[string(b.UID)].Entries[shared.Mapping.MappingID].Invalidated {
		t.Fatal("expected only the first journal to record invalidation")
	}
	restarted := withTestWriter(e, e.Writer)
	restarted.Reader = claimReadFault{Reader: e.Reader}
	must(t, restarted.refreshClaims(ctx, db))
	db, err = e.recover(ctx)
	must(t, err)
	for _, ref := range []*responsibility{first, shared} {
		v := db[ref.Owner.MappingUID].Entries[ref.Mapping.MappingID]
		if !v.Invalidated || !v.Cleaning || v.RequestID != first.RequestID {
			t.Fatal("invalidation did not survive interrupted propagation")
		}
	}
	v := db[string(b.UID)].Entries[isolated.Mapping.MappingID]
	if v.Invalidated || v.Cleaning || !e.canUseReservation(ctx, v) {
		t.Fatal("unrelated port lost its valid protection")
	}
}
