package controller

import (
	"reflect"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestMappingSummary(t *testing.T) {
	a := &api.NATMapping{}
	a.Generation = 3
	r := mapping.Request{App: a}
	ep := api.EndpointResult{ConfigSynced: "True", Eligible: "True", Applied: "True", RuntimeVerified: "True", LastAppliedAt: "2026-01-01T00:00:00Z", LastCheckedAt: "2026-01-01T00:00:01Z"}
	result := api.MappingResult{MappingID: "x", ConfigSynced: "True", Eligible: "True", Reason: "Existing", Endpoints: []api.EndpointResult{ep}}
	s := api.NATMappingStatus{ObservedGeneration: a.Generation, Decisions: []api.Decision{{MappingID: "x"}}, Mappings: []api.MappingResult{result}}
	check := func(state string, ready metav1.ConditionStatus, confirmed, attempted, waiting int64) {
		t.Helper()
		summarize(&s, r)
		mappingReady(a, &s)
		if s.Summary == nil || s.Summary.State != state || s.Summary.Confirmed != confirmed || s.Summary.Attempted != attempted || s.Summary.Waiting != waiting ||
			len(s.Conditions) != 1 || s.Conditions[0].Type != "Ready" || s.Conditions[0].Status != ready || s.Conditions[0].ObservedGeneration != a.Generation {
			t.Fatalf("expected %s %s, got %+v, %v", state, ready, s.Summary, s.Conditions)
		}
	}
	check("Ready", metav1.ConditionTrue, 1, 1, 0)
	if s.Summary.LastCheckedAt != ep.LastCheckedAt {
		t.Fatal("lost check time")
	}
	a.Status = s
	check("Ready", metav1.ConditionTrue, 1, 1, 0)
	if !reflect.DeepEqual(a.Status, s) {
		t.Fatal("condition churn")
	}
	s.Decisions = append(s.Decisions, api.Decision{Reason: "WaitingVIP"})
	check("PartialSuccess", metav1.ConditionFalse, 1, 1, 1)
	s.Decisions[1].Reason = "OperationUnknown"
	check("Degraded", metav1.ConditionUnknown, 1, 1, 0)
	s.Mappings[0].Endpoints[0].RuntimeVerified = "False"
	check("Degraded", metav1.ConditionFalse, 0, 1, 0)
	s.Decisions = s.Decisions[:1]
	check("Failed", metav1.ConditionFalse, 0, 1, 0)
	s.Mappings = nil
	for _, reason := range []string{"WaitingVIP", "WaitingGroup", "StaticAddressUnavailable", "ClaimPending"} {
		s.Decisions[0] = api.Decision{Reason: reason}
		check("Pending", metav1.ConditionFalse, 0, 0, 1)
	}
	s.Decisions[0].Reason = "IdentityUnknown"
	check("Degraded", metav1.ConditionUnknown, 0, 0, 0)
}

func TestMappingCapacityProjection(t *testing.T) {
	c, r, v := existingMapping()
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = append(r.Gateway.Spec.ExternalIPGroups[0].Addresses, "203.0.113.11")
	r.Policy.Limit = 1
	r.Resolve()
	c.input.Requests[0] = r
	for _, ch := range r.Choices {
		for _, o := range ch.Options {
			c.input.Facts.Decisions[o.Mapping.MappingID] = "Allow"
		}
	}
	check := func(listed, omitted int64) {
		t.Helper()
		c.input.Requests[0] = r
		s := projectStatus(mapping.IndexRequest(r, c.input.Plans()), c.db, c.input.Facts, true, nil)
		summarize(&s, r)
		if s.Reason != "CapacityExceeded" || s.Summary == nil || s.Summary.Limit != 1 || s.Summary.Listed != listed ||
			s.Summary.Unexpanded != omitted || s.Summary.LowerBound != r.CountLowerBound || int64(len(s.Mappings)) != listed ||
			listed == 1 && s.Mappings[0].MappingID != v.Mapping.MappingID {
			t.Fatal("incorrect retention or truncation", s.Summary)
		}
	}
	check(1, 1)
	r.Choices = nil
	r.Reason = "CapacityExceeded"
	r.LogicalCount = mapping.MaxChoices + 1
	r.CountLowerBound = true
	check(1, mapping.MaxChoices)
	r.Gateway.Spec.Policies = nil
	check(0, mapping.MaxChoices+1)
	r.App.Status = api.NATMappingStatus{Summary: &api.MappingSummary{State: "Failed", Unexpanded: 900}}
	r.Reason = "ReferenceDenied"
	c.input.Requests[0] = r
	c.invalidate(t.Context())
	if r.App.Status.Summary != nil || r.App.Status.Reason != "ReferenceDenied" || len(r.App.Status.Conditions) != 1 ||
		r.App.Status.Conditions[0].Status != metav1.ConditionFalse {
		t.Fatal("summary-only disclosure after revocation")
	}
}

func TestWaitingProjection(t *testing.T) {
	_, _, v := existingMapping()
	d := api.Decision{Eligible: "True", Reason: "Existing"}
	rev := "3"
	o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: new(bool), Retiring: new(bool)},
		Mappings:   []gateway.Declaration{{Mapping: v.Mapping, BaseRevision: v.Base, MappingVersion: v.Version, Phase: "Active"}}}
	row := &o.Mappings[0]
	for _, reason := range []string{"CapacityExceeded", "AdminConflict", "untrusted-device-detail"} {
		row.Reasons = []string{reason}
		row.Waiting = []gateway.Waiting{{Address: v.Mapping.ExternalAddress, Reason: reason}}
		x := v.mappingResult(mapping.Facts{Revision: rev, Observation: o}, d)
		if len(x.Endpoints) != 0 || len(x.Waiting) != 1 || x.Waiting[0].Address != v.Mapping.ExternalAddress {
			t.Fatal("waiting lost or attempted")
		}
		got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{x}})
		if got.Waiting != 1 || got.Attempted != 0 || got.Confirmed != 0 {
			t.Fatal("inconsistent waiting")
		}
		if reason == "untrusted-device-detail" {
			if x.Waiting[0].Reason != "Unknown" || got.State != "Degraded" {
				t.Fatal("untrusted reason")
			}
		} else if x.Waiting[0].Reason != reason || got.State != "Pending" {
			t.Fatal("known waiting", got.State)
		}
	}
	row.MappingVersion = rev
	x := v.mappingResult(mapping.Facts{Revision: rev, Observation: o}, d)
	if len(x.Waiting) > 0 {
		t.Fatal("joined a different version")
	}
	o.Mappings = nil
	x = v.mappingResult(mapping.Facts{Revision: rev, Observation: o}, d)
	s := api.NATMappingStatus{Mappings: []api.MappingResult{x}}
	summarize(&s, mapping.Request{App: &api.NATMapping{}})
	mappingReady(&api.NATMapping{}, &s)
	if x.Reason != "DeclarationMissing" || x.ConfigSynced != "False" || s.Summary.State != "Failed" || s.Conditions[0].Status != metav1.ConditionFalse {
		t.Fatal("complete read of a missing admitted declaration must be a known failure")
	}
	s.Mappings[0].Reason = "OperationUnknown"
	if assess(&s).State != "Degraded" {
		t.Fatal("unknown operation reported a definitive result")
	}
}

func TestHistoricalSummaryIsNotReady(t *testing.T) {
	_, _, v := existingMapping()
	v.EndpointVersion = "2"
	v.Phase = "Active"
	v.History = []mapping.History{{EndpointKey: mapping.EndpointKey{MappingID: v.Mapping.MappingID, MappingVersion: v.Version, Address: gateway.ParseAddress(v.Mapping.ExternalAddress), EndpointVersion: v.EndpointVersion},
		Entry: mapping.Entry{AppliedAt: time.Unix(1, 0), CheckedAt: time.Unix(2, 0), Commit: mapping.Yes, Runtime: mapping.Yes}}}
	check := func(count int64) {
		t.Helper()
		x := v.mappingResult(mapping.Facts{Reason: "GatewayUnknown"}, api.Decision{Reason: "GatewayUnknown", Eligible: "Unknown"})
		s := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{x}})
		if s.Confirmed != count || s.State != "Degraded" || x.Endpoints[0].RuntimeVerified == "True" {
			t.Fatal("lost or promoted historical evidence", s)
		}
	}
	check(1)
	v.Op = &operation{Pending: true}
	check(0)
	v.Op = nil
	v.Invalidated = true
	check(0)
}

func TestSharedHistoryRequiresKnownCapabilityLoss(t *testing.T) {
	c, r, v := existingMapping()
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = []api.Name{"203.0.113.10", "203.0.113.11", "203.0.113.12", "203.0.113.13", "203.0.113.14"}
	r.Resolve()
	c.input.Requests[0] = r
	// Four admitted addresses share a target. A fifth has no admission.
	for _, ch := range r.Choices[:4] {
		entry := *v
		entry.Candidate = ch.Options[0]
		entry.EndpointVersion, entry.Phase = "2", "Active"
		m := entry.Mapping
		entry.History = []mapping.History{{EndpointKey: mapping.EndpointKey{MappingID: m.MappingID, MappingVersion: entry.Version,
			Address: gateway.ParseAddress(m.ExternalAddress), EndpointVersion: entry.EndpointVersion},
			Entry: mapping.Entry{AppliedAt: time.Unix(1, 0), CheckedAt: time.Unix(2, 0), Commit: mapping.Yes, Runtime: mapping.Yes}}}
		c.db["a"].Entries[m.MappingID] = &entry
	}
	c.input.Old = c.db.Prior("edge")
	check := func(f mapping.Facts, reason, state string, confirmed int64) {
		t.Helper()
		c.input.Facts = f
		plans := c.input.Plans()
		for _, p := range plans {
			if p.Action == mapping.Add || p.Reason == "Existing" || p.Selected || p.Action == mapping.Cleanup {
				t.Fatalf("unexpected expansion, recovery or cleanup during %s", reason)
			}
		}
		s := c.results(t.Context(), r, plans, c.db, f, true)
		got := assess(&s)
		if len(s.Mappings) != 4 || got.State != state || got.Confirmed != confirmed || got.Attempted != 4 {
			t.Fatalf("%s: wrong status for shared history: %+v", reason, got.MappingSummary)
		}
		for _, m := range s.Mappings {
			if m.Reason != reason || m.Eligible == "True" || m.Endpoints[0].RuntimeVerified == "True" ||
				m.Endpoints[0].PreviouslyConfirmed != (confirmed != 0) {
				t.Fatalf("unexpected shared result %s / %s", m.Reason, m.Eligible)
			}
		}
	}
	check(incompleteObservation(t), "GatewayUnknown", "Degraded", 4)
	check(mapping.Facts{Reason: "Backoff"}, "Backoff", "Degraded", 4)
	check(mapping.Facts{Reason: "GatewayUnknown", InvalidatedRead: true}, "GatewayUnknown", "Degraded", 0)
	check(mapping.Facts{Revision: "3", Capabilities: gateway.Capabilities{Compatibility: "Full"}},
		"UnsupportedProfile", "Failed", 0)
}

func TestGatewayCapacityBindsRevision(t *testing.T) {
	c, _, _ := existingMapping()
	g := c.input.Gateway
	f := c.input.Facts
	rev := f.Revision
	f.Capabilities = gateway.Capabilities{Header: gateway.Header{Revision: &rev}, Permissions: []string{"Read"}, Limits: gateway.Limits{MaxMappings: 4, MaxEndpoints: 3}, Profiles: []gateway.Profile{{Family: "IPv4", Mode: "DNAT", Protocol: "TCP", AddressType: "Static", MultipleExternalEntries: []string{"Ports"}}}}
	n := uint64(2)
	f.Status = gateway.Status{Header: f.Capabilities.Header, Limits: f.Capabilities.Limits, Usage: gateway.Usage{Endpoints: &n}}
	management(g, f)
	if g.Status.Capacity == nil || *g.Status.Capacity.Endpoints != 2 || g.Status.Capacity.Mappings != nil || len(g.Status.Profiles) != 1 {
		t.Fatal("usage missing or unknown coerced to zero")
	}
	f.InvalidatedRead = true
	management(g, f)
	if g.Status.Capacity != nil || len(g.Status.Profiles) > 0 {
		t.Fatal("retained stale capacity")
	}
}

func TestStableUnresolvedSummary(t *testing.T) {
	c, r, _ := existingMapping()
	r.Reason = "WaitingService"
	s := inactiveStatus(r, r.Reason, c.db[string(r.App.UID)])
	summarize(&s, r)
	s.StartedUID, s.StartBinding = r.App.Status.StartedUID, r.App.Status.StartBinding
	mappingReady(r.App, &s)
	r.App.Status = s
	before := r.App.DeepCopy()
	c.input.Requests = []mapping.Request{r}
	// No status client is available. Identical publication must not write.
	c.Client = nil
	c.invalidate(t.Context())
	if !reflect.DeepEqual(r.App.Status, before.Status) || r.App.Status.Summary == nil || r.App.Status.Summary.Waiting != 1 {
		t.Fatal("unstable waiting status")
	}
}

func TestDynamicMixedEndpointOrder(t *testing.T) {
	pending := dynamicAttempt("2001:db8::1", "12", 12)
	pending.Commit = gateway.Commit{Result: "Pending"}
	pending.Runtime = gateway.Runtime{Result: "Unknown"}
	missing := dynamicAttempt("2001:db8::2", "13", 13)
	missing.Runtime.Result = "Missing"
	mismatch := dynamicAttempt("2001:db8::3", "14", 14)
	mismatch.Runtime.Result = "Mismatch"
	for _, tc := range []struct {
		other         gateway.Endpoint
		reason, state string
		unknown       bool
	}{
		{pending, "PendingVerification", "Degraded", true},
		{mismatch, "RuntimeMismatch", "Failed", false},
	} {
		for _, endpoints := range [][]gateway.Endpoint{{tc.other, missing}, {missing, tc.other}} {
			v, o := dynamicObservation(t)
			o.Mappings[0].Reasons = nil
			o.Mappings[0].Endpoints = endpoints
			if !o.Valid() {
				t.Fatal("invalid fixture")
			}
			v.inspect(o, true)
			f := mapping.Facts{Revision: *o.Revision, Observation: o}
			row := api.Decision{Reason: "Existing", Eligible: "True"}
			v.projectReason(&row, f)
			m := v.mappingResult(f, row)
			got := assess(&api.NATMappingStatus{Mappings: []api.MappingResult{m}})
			if m.Reason != tc.reason || got.State != tc.state || got.unknown != tc.unknown || !got.failed || got.Attempted != 2 || got.Confirmed != 0 {
				t.Fatalf("mixed endpoints projected as %s, %+v", m.Reason, got)
			}
		}
	}
}
