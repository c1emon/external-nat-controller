package controller

import (
	"fmt"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func dynamicObservation(t *testing.T) (*responsibility, gateway.Observation) {
	t.Helper()
	c := firewallCandidate(t, "DNAT")
	c.Mapping.AddressType, c.Mapping.ExternalAddress = "Dynamic", ""
	var err error
	c.Mapping, err = mapping.Identify(c.Owner, c.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	v := &responsibility{Candidate: c, Generation: 1, Policy: "p", Base: "10", Op: &operation{ID: "create", Term: "term", Round: "round", Kind: "Create", Expected: "10", Pending: true}}
	v.Service.Namespace, v.Service.Name = "default", "svc"
	rev := "100"
	o := gateway.Observation{
		Header:     gateway.Header{APIVersion: "v1", Revision: &rev},
		Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: new(bool), Retiring: new(bool)},
		Mappings:   []gateway.Declaration{{Mapping: c.Mapping, BaseRevision: "10", MappingVersion: "11", Phase: "Active", Reasons: []string{"WaitingForAddress"}}},
	}
	return v, o
}

func dynamicAttempt(addr, version string, sec int64) gateway.Endpoint {
	at := time.Unix(sec, 0).UTC()
	return gateway.Endpoint{Address: addr, EndpointVersion: version, Category: "GlobalUnicast", Commit: gateway.Commit{Result: "Succeeded", AppliedAt: &at}, Runtime: gateway.Runtime{Result: "Match", CheckedAt: &at}}
}

func TestDynamicJournalPromotion(t *testing.T) {
	c, q, r := firewallCycle(t)
	v, o := dynamicObservation(t)
	add := func(candidate mapping.Candidate) {
		t.Helper()
		if err := c.prepareReservation(t.Context(), c.db, q.App, mapping.Plan{Candidate: candidate, PolicyVersion: "p"}, func() bool { return true }); err != nil {
			t.Fatal(err)
		}
	}
	add(q.Choices[0].Options[0])
	add(v.Candidate)
	if r.Format != 3 || len(r.Entries) != 2 {
		t.Fatal("dynamic did not promote format")
	}
	direct := firewallCandidate(t, "Firewall")
	direct.Mapping.TargetPort, direct.Mapping.ExternalPort = 444, 444
	var err error
	direct.Mapping, err = mapping.Identify(direct.Owner, direct.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	add(direct)
	if r.Format != 3 || len(r.Entries) != 3 {
		t.Fatal("direct downgraded format")
	}
	v.inspect(o, true)
	o.Mappings[0].Reasons = nil
	o.Mappings[0].Endpoints = []gateway.Endpoint{dynamicAttempt("2001:0db8::1", "12", 12), dynamicAttempt("2001:db8::2", "15", 15)}
	v.inspect(o, true)
	v.Cleaning, v.ModeChanged = true, true
	r.Entries[v.Mapping.MappingID] = v
	r.secret.Data, err = encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decode(r.secret)
	if err != nil {
		t.Fatal(err)
	}
	saved := got.Entries[v.Mapping.MappingID]
	if got.Format != 3 || !saved.ModeChanged || len(saved.History) != 2 || saved.History[0].Address.String() != "2001:db8::1" {
		t.Fatal("bad dynamic recovery")
	}
	for _, format := range []int{1, 2, 4} {
		j := got.journal
		j.Format = format
		if j.valid() {
			t.Fatal("accepted incompatible format", format)
		}
	}
	for _, addr := range []string{"192.0.2.1", "::ffff:192.0.2.1", "fe80::1%en0", ""} {
		v.History[0].Address = gateway.ParseAddress(addr)
		if r.valid() {
			t.Fatal("accepted malformed dynamic attempt", addr)
		}
	}
}

func TestDynamicEndpointLifecycle(t *testing.T) {
	v, o := dynamicObservation(t)
	d := &o.Mappings[0]
	a, b := dynamicAttempt("2001:db8::1", "12", 12), dynamicAttempt("2001:db8::2", "15", 15)
	check := func(confirmed, attempted, waiting int64, state string) api.MappingResult {
		t.Helper()
		v.inspect(o, true)
		f := mapping.Facts{Revision: *o.Revision, Observation: o}
		row := api.Decision{Reason: "Existing", Eligible: "True"}
		v.projectReason(&row, f)
		m := v.mappingResult(f, row)
		got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{m}})
		if got.Confirmed != confirmed || got.Attempted != attempted || got.Waiting != waiting || got.State != state || m.ConfigSynced != "True" || m.MappingVersion != "11" {
			t.Fatalf("bad dynamic projection %+v %+v", got, m)
		}
		return m
	}
	if m := check(0, 0, 1, "Pending"); m.Reason != "WaitingForAddress" || v.needsFence() || v.Op.Pending || v.Withdrawn {
		t.Fatal("lost receipt or empty admission")
	}
	d.Reasons = nil
	d.Endpoints = []gateway.Endpoint{a}
	d.Waiting = []gateway.Waiting{{Address: "2001:0db8::2", Reason: "CapacityExceeded"}}
	if m := check(1, 1, 1, "PartialSuccess"); m.Waiting[0].Address != b.Address {
		t.Fatal("waiting not normalized")
	}
	d.Reasons = []string{"AdminConflict"}
	d.Waiting[0].Reason = "AdminConflict"
	check(1, 1, 1, "PartialSuccess")
	d.Waiting = append(d.Waiting, gateway.Waiting{Address: "2001:db8::3", Reason: "EntryConflict"})
	for range 2 {
		m := check(1, 1, 2, "PartialSuccess")
		if m.Reason != "AdminConflict" || m.Waiting[0].Address != b.Address {
			t.Fatal("waiting diagnosis depends on gateway order")
		}
		d.Waiting[0], d.Waiting[1] = d.Waiting[1], d.Waiting[0]
	}
	d.Reasons = nil
	d.Waiting = nil
	d.Endpoints = []gateway.Endpoint{b, a}
	check(2, 2, 0, "Ready")
	d.Endpoints = []gateway.Endpoint{a}
	if m := check(1, 1, 0, "Ready"); m.Endpoints[0].EndpointVersion != "12" || v.EndpointVersion != "15" || len(v.History) != 1 {
		t.Fatal("latest withdrawal hid older address")
	}
	// A new attempt can have the same whole-second timestamp. Only
	// the version changes. Replaying retired B must never promote it.
	d.Endpoints = []gateway.Endpoint{a, b}
	for range 2 {
		if m := check(1, 1, 0, "Degraded"); m.Reason != "PendingVerification" || m.Endpoints[0].Address != a.Address {
			t.Fatal("retired attempt was adopted or surviving address hidden")
		}
	}
	b = dynamicAttempt(b.Address, "16", 15)
	d.Endpoints = []gateway.Endpoint{b}
	check(1, 1, 0, "Ready")
	d.Endpoints = []gateway.Endpoint{dynamicAttempt(a.Address, "19", 19), b}
	m := check(2, 2, 0, "Ready")
	if m.Endpoints[0].LastAppliedAt != stamp(time.Unix(19, 0)) || m.Endpoints[1].LastAppliedAt != stamp(time.Unix(15, 0)) {
		t.Fatal("timestamps moved across versions")
	}
	d.Endpoints[0].Reasons = []string{"FutureFault"}
	check(1, 2, 0, "Degraded")
	d.Endpoints[0].Reasons = nil
	d.Endpoints[0].Category = "ULA"
	check(1, 2, 0, "Degraded")
	d.Endpoints = nil
	d.Phase, d.Reasons = "Paused", []string{"LinkDown"}
	check(0, 0, 1, "Pending")
	if len(v.History) != 0 || v.EndpointVersion != "19" || v.Withdrawn {
		t.Fatal("paused did not retire attempts safely")
	}
}

func TestDynamicContraryAndCleanup(t *testing.T) {
	v, o := dynamicObservation(t)
	d := &o.Mappings[0]
	d.Reasons = nil
	d.Endpoints = []gateway.Endpoint{dynamicAttempt("2001:db8::1", "12", 12), dynamicAttempt("2001:db8::2", "15", 15)}
	v.inspect(o, true)
	o.Coverage.Declarations = false
	d.Endpoints = d.Endpoints[1:]
	ep := &d.Endpoints[0]
	ep.Runtime.Result = "Mismatch"
	v.inspect(o, false)
	if len(v.History) != 2 || v.History[1].InvalidatedAt.IsZero() || v.History[0].Commit != mapping.Yes {
		t.Fatal("partial mismatch lost scope")
	}
	ep.Runtime.Result = "Match"
	o.Coverage.Declarations = true
	o.Coverage.Runtime = false
	v.inspect(o, true)
	if len(v.History) != 2 || v.History[1].Commit != mapping.No {
		t.Fatal("partial read pruned unresolved history")
	}
	o.Coverage.Runtime = true
	v.inspect(o, true)
	if len(v.History) != 1 || v.History[0].Commit != mapping.No {
		t.Fatal("equal timestamp cleared mismatch")
	}
	late := time.Unix(16, 0)
	ep.Runtime.CheckedAt = &late
	v.inspect(o, true)
	if v.History[0].Commit != mapping.Yes || !v.History[0].InvalidatedAt.IsZero() {
		t.Fatal("fresh check not recognized")
	}
	v.Cleaning = true
	v.register(&operation{Kind: "Delete", Expected: "12", Pending: true})
	o.Mappings = nil
	*o.Revision = "14"
	v.inspect(o, false)
	v.withdraw(o, true)
	if v.Withdrawn || len(v.History) != 1 {
		t.Fatal("stale absence released evidence")
	}
	*o.Revision = "17"
	o.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "Unknown"}}
	v.withdraw(o, true)
	if v.Withdrawn {
		t.Fatal("risk released claim")
	}
	o.Risks = nil
	v.inspect(o, false)
	v.withdraw(o, true)
	if !v.clearForHandoff(o) || len(v.History) != 0 {
		t.Fatal("complete cleanup failed")
	}
}

func TestDynamicEmptyClaimDeletion(t *testing.T) {
	v, o := dynamicObservation(t)
	v.Owner.Class, v.Reservation = mapping.IncusClass, "Cooperative"
	var err error
	v.Mapping, err = mapping.Identify(v.Owner, v.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	o.Mappings[0].Mapping = v.Mapping
	v.initializeReservation(policySA, nil)
	v.ReservationUID, v.ReservationGeneration, v.RequestGeneration = "claim", 1, 1
	v.inspect(o, true)
	id := v.RequestID
	when := meta.Now()
	x := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), UID: "claim", Generation: 2, Finalizers: []string{finalizer}, DeletionTimestamp: &when, Annotations: map[string]string{termKey: "term", purpose: "edge"}}, Spec: v.claimSpec(), Status: VIPReservationClaimStatus{ObservedGeneration: 2, RequestID: id, Result: "Reserved"}}
	e := Engine{Store: &Store{Namespace: "system", Controller: policySA, ClaimAccess: true}, writer: &writer{term: "term"}}
	if !v.observeClaimIdentity(x, "edge") || e.claimReason(v, x, false) != "" || e.claimReason(v, x, true) != "ClaimDeleting" {
		t.Fatal("wrong read or write authorization after deletion")
	}
	v.withdraw(o, true)
	if v.Withdrawn || v.clearForHandoff(o) || v.Cleaning || v.RequestID != id || v.readyForRenewal() {
		t.Fatal("empty active declaration lost claim")
	}
	v.invalidateReservation()
	v.withdraw(o, true)
	if !v.Cleaning || v.Withdrawn || v.readyForRenewal() {
		t.Fatal("renewed before device withdrawal")
	}
}

func TestDynamicEvidenceCapacity(t *testing.T) {
	c, q, r := firewallCycle(t)
	v, o := dynamicObservation(t)
	r.Format = 3
	r.Entries[v.Mapping.MappingID] = v
	d := &o.Mappings[0]
	old := dynamicAttempt("2001:db8::1", "12", 12)
	d.Reasons, d.Endpoints = nil, []gateway.Endpoint{old}
	v.inspect(o, true)
	var err error
	r.secret.Data, err = encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	d.Endpoints = nil
	for i := 1; i <= 5000; i++ {
		d.Endpoints = append(d.Endpoints, dynamicAttempt(fmt.Sprintf("2001:db8::%x", i), "15", 15))
	}
	d.Endpoints[0].Runtime.Result = "Missing"
	v.inspect(o, true)
	if err := r.reserveCleanup(); err != nil || v.EvidenceGap == nil || v.EvidenceGap.Unix() != 15 || v.EndpointVersion != "15" || !recordFits(r, resultReserve) || fits(&api.NATMapping{}, r, 1) {
		t.Fatal("overflow did not preserve a cleanup fence", err, len(v.History), v.EvidenceGap, v.EndpointVersion)
	}
	r.secret.Data, err = encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	r, err = decode(r.secret)
	if err != nil {
		t.Fatal(err)
	}
	c.Reader = fake.NewClientBuilder().WithObjects(r.secret).Build()
	if c.capacity(t.Context(), q.App, 2) || !c.capacity(t.Context(), q.App, 0) {
		t.Fatal("compacted evidence must block expansion but permit a strict reduction")
	}
	v = r.Entries[v.Mapping.MappingID]
	if len(v.History) != 0 || v.CompleteThrough != "12" {
		t.Fatal("compaction restored the old attempt or retired the new one")
	}
	d.Endpoints = append(d.Endpoints[:1], old)
	for sec := int64(13); sec <= 15; sec++ {
		checked := time.Unix(sec, 0)
		d.Endpoints[0].Runtime.CheckedAt = &checked
		if sec > 13 {
			d.Endpoints[0].Runtime.Result = "Match"
		}
		if ev := v.inspect(o, true); !ev.Uncertain || len(v.History) != 1 || v.History[0].EndpointVersion != "15" {
			t.Fatal("compaction admitted a replay or hid the new attempt")
		}
		if v.EvidenceGap == nil {
			t.Fatal("old evidence promoted after overflow", sec)
		}
	}
	d.Endpoints = d.Endpoints[:1]
	late := time.Unix(16, 0)
	d.Endpoints[0].Runtime.CheckedAt = &late
	v.inspect(o, true)
	if err := r.reserveCleanup(); err != nil || v.EvidenceGap != nil || len(v.History) != 1 || !fits(&api.NATMapping{}, r, 1) {
		t.Fatal("shrink did not recover capacity", err)
	}
	for i := 16; i <= 100; i++ {
		d.Endpoints[0] = dynamicAttempt(fmt.Sprintf("2001:db8::%x", i), fmt.Sprint(i), int64(i))
		v.inspect(o, true)
	}
	if len(v.History) != 1 || v.History[0].EndpointVersion != "100" {
		t.Fatal("churn accumulated stale evidence")
	}
	app := &api.NATMapping{}
	app.Annotations = map[string]string{"padding": strings.Repeat("x", (1<<20)-32768-2048)}
	if !appFits(app, 1) || appFitsExtra(app, 1, 4096) {
		t.Fatal("ignored status expansion")
	}
}

func TestDynamicStoppedRestoreCorrelation(t *testing.T) {
	v, o := dynamicObservation(t)
	d := &o.Mappings[0]
	v.inspect(o, true)
	f := mapping.Facts{Observation: o, Revision: *o.Revision, Decisions: map[string]string{v.Mapping.MappingID: "Allow"}}
	if v.restorable(f) {
		t.Fatal("empty active declaration treated as stopped")
	}
	d.Reasons, d.Phase = nil, "Stopped"
	v.inspect(o, true)
	f.Decisions[v.Mapping.MappingID] = "Deny"
	if v.restorable(f) {
		t.Fatal("restored without current authorization")
	}
	f.Decisions[v.Mapping.MappingID] = "Allow"
	if !v.restorable(f) {
		t.Fatal("explicitly authorized stopped declaration cannot restore")
	}
	v.register(&operation{Kind: "Restore", Expected: "100", Pending: true})
	*o.Revision = "101"
	d.Phase, d.MappingVersion, d.BaseRevision = "Active", "101", "99"
	v.inspect(o, true)
	if !v.Op.Pending || v.Version != "11" {
		t.Fatal("foreign base resolved lost restore")
	}
	d.BaseRevision = "100"
	v.inspect(o, true)
	if v.Op.Pending || v.Version != "101" || v.Base != "100" || v.Phase != "Active" || len(v.History) != 0 {
		t.Fatal("empty restored version did not resolve")
	}
}

func TestDynamicIPv4LogicalWaiting(t *testing.T) {
	v, o := dynamicObservation(t)
	v.Mapping.Family, v.Mapping.TargetAddress = "IPv4", "192.0.2.42"
	var err error
	v.Mapping, err = mapping.Identify(v.Owner, v.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	d := &o.Mappings[0]
	d.Mapping = v.Mapping
	for _, reason := range []string{"AddressAmbiguous", "Stabilizing", "UnexpectedDiagnostic"} {
		d.Reasons = []string{reason}
		v.inspect(o, true)
		x := v.mappingResult(mapping.Facts{Revision: *o.Revision, Observation: o}, api.Decision{Eligible: "True", Reason: "Existing"})
		got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{x}})
		if reason == "UnexpectedDiagnostic" {
			if got.State != "Degraded" || x.Reason != "PendingVerification" {
				t.Fatal("untrusted diagnostic treated as waiting")
			}
		} else if x.Reason != reason || got.State != "Pending" || got.Waiting != 1 || got.Attempted != 0 || len(x.Waiting) != 0 || v.Withdrawn {
			t.Fatal("incorrect zero address result", reason)
		}
	}
	d.Reasons = nil
	d.Endpoints = []gateway.Endpoint{dynamicAttempt("203.0.113.1", "13", 13), dynamicAttempt("203.0.113.2", "14", 14)}
	v.inspect(o, true)
	x := v.mappingResult(mapping.Facts{Revision: *o.Revision, Observation: o}, api.Decision{Eligible: "True", Reason: "Existing"})
	if got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{x}}); got.State != "Degraded" || got.Confirmed != 0 || got.Attempted != 2 {
		t.Fatal("ambiguous IPv4 reported open")
	}
	d.Endpoints = nil
	d.Waiting = []gateway.Waiting{{Address: "203.0.113.1", Reason: "EntryConflict"}, {Address: "203.0.113.2", Reason: "CapacityExceeded"}}
	if ev := v.inspect(o, true); !ev.Uncertain || ev.CompleteSet || len(v.History) != 2 {
		t.Fatal("ambiguous IPv4 waiting list retired unresolved attempts")
	}
}

func TestDynamicPartialVersionFence(t *testing.T) {
	for _, commit := range []string{"Pending", "Unknown", "Succeeded"} {
		v, o := dynamicObservation(t)
		d := &o.Mappings[0]
		d.Reasons = nil
		d.Endpoints = []gateway.Endpoint{dynamicAttempt("2001:db8::1", "12", 12)}
		v.inspect(o, true)
		o.Coverage.Declarations = false
		ep := dynamicAttempt("2001:db8::2", "19", 19)
		if commit != "Succeeded" {
			ep.Commit = gateway.Commit{Result: commit}
			ep.Runtime = gateway.Runtime{Result: "Unknown"}
		}
		d.Endpoints = []gateway.Endpoint{ep}
		v.negative(o)
		if v.EndpointVersion != "19" || len(v.History) != 2 || v.History[1].Commit != mapping.Unknown || !v.History[1].AppliedAt.IsZero() {
			t.Fatal("unfenced or promoted partial attempt", commit)
		}
		v.Cleaning = true
		v.register(&operation{Kind: "Delete", Expected: "15", Pending: true})
		o.Mappings = nil
		o.Coverage.Declarations = true
		*o.Revision = "17"
		v.withdraw(o, true)
		if v.Withdrawn {
			t.Fatal("early withdrawal", commit)
		}
		*o.Revision = "20"
		v.withdraw(o, true)
		if !v.clearForHandoff(o) {
			t.Fatal("valid withdrawal blocked", commit)
		}
	}
}
