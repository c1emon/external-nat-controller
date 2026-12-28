package controller

import (
	"slices"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// The same bound Claim can outlive a rejected Create. Do not turn the
// journal entry into an admitted declaration when a budget changes.
func TestCapacityRetainsRejectionAndClaim(t *testing.T) {
	c, r, _ := existingMapping()
	r.Policy = mapping.ParsePolicy(`defaultFamilies: [IPv4]
vipReservation:
  byClass: {incus-lb.clemon.icu/ovn: Cooperative}
  deployments:
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["192.0.2.0/24"]
      watchNamespaces: [default]`)
	class := mapping.IncusClass
	r.Service.Spec.LoadBalancerClass = &class
	r.Resolve()
	v := &responsibility{Candidate: r.Choices[0].Options[0], Rejection: "EntryConflict", Service: target(r.App)}
	id := v.Mapping.MappingID
	c.db["a"].Entries = map[string]*responsibility{id: v}
	c.input.Old = c.db.Prior("edge")
	c.input.Facts.Decisions = map[string]string{id: "Allow"}
	c.writer, c.Controller, c.ClaimAccess = &writer{term: "term"}, policySA, true
	c.claimSynced.Store(true)
	v.initializeReservation(c.Controller, nil)
	v.ReservationUID, v.ReservationGeneration, v.RequestGeneration = "bound", 1, 1
	x := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), UID: "bound", Generation: 1,
		Annotations: map[string]string{termKey: c.writer.term, purpose: "edge"}, Finalizers: []string{finalizer}}, Spec: v.claimSpec()}
	x.Status = VIPReservationClaimStatus{ObservedGeneration: 1, RequestID: v.RequestID, Result: "Reserved"}
	reader := &publicationReader{Reader: c.Reader, claim: x}
	c.Reader = reader

	publish := func(request mapping.Request, fits bool) api.NATMappingStatus {
		c.input.Requests[0] = request
		_, plans := c.input.PlanRequests(func(mapping.RequestPlan) bool { return fits })
		q := plans["a"]
		reads := statusReads{snap: Snapshot{Policy: request.Policy, Current: true, claimRequester: policySA}}
		lookup := reads.forRequest(t.Context(), c.Engine, q.Request, c.db)
		s := projectStatus(q, c.db, c.input.Facts, true, lookup)
		summarize(&s, q.Request)
		return s
	}
	normal := publish(r, true)
	if len(normal.Decisions) != 1 || normal.Decisions[0].ClaimName != x.Name || normal.Decisions[0].ClaimState != "Reserved" ||
		normal.Decisions[0].Reason != "EntryConflict" || normal.Decisions[0].Eligible != "False" || len(normal.Mappings) != 0 {
		t.Fatal("missing rejection or independent Claim receipt", normal.Decisions)
	}
	limited := r
	limited.Reason, limited.OverLimit, limited.Choices = "CapacityExceeded", true, nil
	for _, s := range []api.NATMappingStatus{publish(r, false), publish(limited, true)} {
		if !slices.Equal(s.Decisions, normal.Decisions) || len(s.Mappings) != 0 || s.Reason != "CapacityExceeded" ||
			s.Eligible != "False" || s.Summary.Listed != 1 || s.Summary.Attempted != 0 || s.Summary.State != "Failed" {
			t.Errorf("budget changed the retained facts: %v, mappings=%d", s.Decisions, len(s.Mappings))
		}
	}
	reader.failClaims = true
	missing := publish(limited, true)
	if len(missing.Decisions) != 1 || missing.Decisions[0].ClaimState != "Unknown" || missing.Decisions[0].Reason != "EntryConflict" ||
		missing.Eligible != "False" || len(missing.Mappings) != 0 || reader.claimGets != 4 {
		t.Error("missing Claim evidence promoted history or hid the rejection")
	}

	// The previous fallback could already have published a logical result.
	// The local pass may retract it but must not synthesize a Claim receipt.
	stale := normal.Decisions[0]
	stale.Reason, stale.Eligible, stale.ClaimName, stale.ClaimState = "CapacityExceeded", "Unknown", "", ""
	limited.App.Status = api.NATMappingStatus{Reason: "CapacityExceeded", Decisions: []api.Decision{stale},
		Mappings: []api.MappingResult{{MappingID: id, Eligible: "Unknown"}}}
	c.invalidate(t.Context())
	got := limited.App.Status
	if len(got.Mappings) != 0 || len(got.Decisions) != 1 || got.Decisions[0].Reason != v.Rejection ||
		got.Decisions[0].Eligible != "False" || got.Decisions[0].ClaimState != "" || reader.claimGets != 4 {
		t.Fatal("local pass retained a false result or upgraded Claim evidence")
	}
	reader.failClaims = false
	c.input.Facts = mapping.Facts{Reason: "GatewayUnknown"}
	offline := publish(r, false)
	if !slices.Equal(offline.Decisions, normal.Decisions) || len(offline.Mappings) != 0 || reader.claimGets != 5 {
		t.Error("lost rejected preparation or current receipt without a selected ID")
	}
	limited.App.Spec.Mappings[0].IPs = nil
	r.Resolve()
	c.input.Facts = mapping.Facts{Revision: "2", Decisions: map[string]string{}}
	for _, o := range r.Choices[0].Options {
		c.input.Facts.Decisions[o.Mapping.MappingID] = "Allow"
	}
	if s := publish(r, true); len(s.Decisions) != 1 || s.Decisions[0].Reason != "AmbiguousVIP" || reader.claimGets != 5 {
		t.Fatal("unexpected unbounded selection")
	}
	ambiguous := publish(r, false)
	if !slices.Equal(ambiguous.Decisions, normal.Decisions) || len(ambiguous.Mappings) != 0 || reader.claimGets != 6 {
		t.Error("a second VIP hid a still authorized rejection")
	}
	limited.App.Status = ambiguous
	c.invalidate(t.Context())
	if !slices.Equal(limited.App.Status.Decisions, normal.Decisions) || reader.claimGets != 6 {
		t.Error("local pass changed a retained row or reread a Claim")
	}
	limited.App.Status = normal
	limited.Gateway.Spec.Policies = nil
	c.input.Requests[0] = limited
	c.invalidate(t.Context())
	for _, s := range []api.NATMappingStatus{limited.App.Status, publish(limited, true)} {
		if len(s.Decisions)+len(s.Mappings) != 0 || s.Summary.Listed != 0 || reader.claimGets != 6 {
			t.Fatal("revoked member read or disclosed")
		}
	}
}

func TestCapacityRetainsOnlyMissingIdentities(t *testing.T) {
	for _, cleaning := range []bool{false, true} {
		c, r, v := existingMapping()
		v.Cleaning = cleaning
		r.App.Spec.Mappings[0].IPs = nil
		port := intstr.FromInt(8443)
		r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{IPs: []api.Name{"192.0.2.1"}, ExternalPorts: &port})
		r.Resolve()
		other := r.Choices[1].Options[0]
		c.db["a"].Entries[other.Mapping.MappingID] = &responsibility{Candidate: other, Base: "1", Version: "2"}
		c.input.Requests[0], c.input.Old = r, c.db.Prior("edge")
		c.input.Facts.Capabilities.Profiles = []gateway.Profile{{Family: "IPv4", Mode: "DNAT", AddressType: "Static",
			Protocol: "TCP", MultipleExternalEntries: []string{"Ports"}}}
		for _, ch := range r.Choices {
			for _, o := range ch.Options {
				c.input.Facts.Decisions[o.Mapping.MappingID] = "Allow"
			}
		}
		_, plans := c.input.PlanRequests(func(mapping.RequestPlan) bool { return false })
		q := plans["a"]
		if q.Rows[0].Reason != "AmbiguousVIP" || q.ByID[v.Mapping.MappingID] != nil || q.ByID[other.Mapping.MappingID] == nil {
			t.Fatal("expected one unresolved choice and one selected identity")
		}
		reads := statusReads{snap: c.Read(t.Context())}
		s := projectStatus(q, c.db, c.input.Facts, true, reads.forRequest(t.Context(), c.Engine, r, c.db))
		summarize(&s, q.Request)
		if s.Summary.Listed != 2 || s.Summary.Unexpanded != 0 || s.Decisions[0].MappingID != other.Mapping.MappingID ||
			s.Decisions[0].Eligible != "True" || s.Decisions[1].Eligible == "True" || s.Summary.State == "Ready" {
			t.Fatal("retained row duplicated or granted eligibility", s.Decisions)
		}
		if cleaning {
			if len(s.Mappings) != 1 || s.Decisions[1] != (api.Decision{Family: "IPv4", Protocol: "TCP", Reason: "Cleaning", Eligible: "False"}) {
				t.Fatal("cleanup was lost or disclosed")
			}
		} else if len(s.Mappings) != 2 || s.Decisions[1].MappingID != v.Mapping.MappingID || s.Decisions[1].Reason != "AmbiguousVIP" {
			t.Fatal("lost the diagnosis of an unresolved admitted member")
		}
		if err := c.publishStatus(t.Context(), r.App, s); err != nil {
			t.Fatal(err)
		}
		c.Client = nil
		c.invalidate(t.Context())
	}
}

func TestJournalStatusAfterRejection(t *testing.T) {
	for _, reason := range []string{"OperationUnknown", "RequestTooLarge"} {
		t.Run(reason, func(t *testing.T) {
			c, r, v := existingMapping()
			eligible := "False"
			if reason == "OperationUnknown" {
				v.Base, v.Version, v.Rejection = "", "", "EntryConflict"
				v.register(&operation{Pending: true, Kind: "Create", Expected: "2"})
				eligible = "Unknown"
			} else {
				v.Phase, v.Rejection = "Stopped", reason
			}
			c.input.Old = c.db.Prior("edge")
			for _, path := range []string{"normal", "storage", "expansion"} {
				req := r
				if path == "expansion" {
					req.Reason, req.OverLimit, req.Choices = "CapacityExceeded", true, nil
				}
				c.input.Requests[0] = req
				_, plans := c.input.PlanRequests(func(mapping.RequestPlan) bool { return path != "storage" })
				q := plans["a"]
				reads := statusReads{snap: c.Read(t.Context())}
				full := projectStatus(q, c.db, c.input.Facts, true, reads.forRequest(t.Context(), c.Engine, req, c.db))
				summarize(&full, q.Request)
				mappingReady(r.App, &full)
				old := r.Choices[0].Decision()
				old.MappingID, old.Reason, old.Eligible = v.Mapping.MappingID, "Existing", "True"
				ep := api.EndpointResult{Eligible: "True", ConfigSynced: "True", Applied: "True", RuntimeVerified: "True",
					LastAppliedAt: "2026-01-01T00:00:00Z", LastCheckedAt: "2026-01-01T00:00:01Z"}
				r.App.Status = api.NATMappingStatus{Reason: full.Reason, Eligible: "True", Decisions: []api.Decision{old},
					Mappings: []api.MappingResult{{MappingID: old.MappingID, MappingVersion: v.Version, Reason: old.Reason,
						Eligible: old.Eligible, ConfigSynced: "True", Endpoints: []api.EndpointResult{ep}}}}
				c.invalidate(t.Context())
				for _, s := range []api.NATMappingStatus{full, r.App.Status} {
					if len(s.Decisions) != 1 || s.Decisions[0].Reason != reason || s.Eligible != eligible ||
						len(s.Mappings) != 1 || s.Mappings[0].MappingVersion != v.Version || s.Mappings[0].Reason != reason ||
						s.Mappings[0].Eligible != eligible || s.Summary.State == "Ready" || s.Summary.Confirmed != 0 ||
						s.Conditions[0].Status == meta.ConditionTrue {
						t.Errorf("%s: lost journal facts or promoted an old result: %v, mappings=%d", path, s.Decisions, len(s.Mappings))
					}
				}
			}
		})
	}
}

func TestCapacityHistoryCannotGrantEligibility(t *testing.T) {
	c, r, v := existingMapping()
	v.EndpointVersion, v.Phase = "2", "Active"
	v.History = []mapping.History{{EndpointKey: mapping.EndpointKey{MappingID: v.Mapping.MappingID, MappingVersion: v.Version,
		Address: gateway.ParseAddress(v.Mapping.ExternalAddress), EndpointVersion: v.EndpointVersion},
		Entry: mapping.Entry{AppliedAt: time.Unix(1, 0), CheckedAt: time.Unix(2, 0), Commit: mapping.Yes, Runtime: mapping.Yes}}}
	r.Reason, r.OverLimit, r.Choices = "CapacityExceeded", true, nil
	c.input.Requests[0], c.input.Old = r, c.db.Prior("edge")
	f := mapping.Facts{Reason: "GatewayUnknown"}
	s := c.results(t.Context(), r, c.input.Plans(), c.db, f, true)
	summarize(&s, r)
	mappingReady(r.App, &s)
	if len(s.Decisions) != 1 || s.Decisions[0].Reason != "GatewayUnknown" || s.Eligible != "Unknown" ||
		len(s.Mappings) != 1 || len(s.Mappings[0].Endpoints) != 1 || s.Mappings[0].Endpoints[0].RuntimeVerified == "True" ||
		s.Summary.State != "Degraded" || s.Summary.Confirmed != 1 || s.Conditions[0].Status == meta.ConditionTrue {
		t.Fatal("history was lost or mistaken for a fresh selection")
	}
}

func TestCapacityCleanupStaysAnonymous(t *testing.T) {
	for _, reason := range []string{"Cleaning", "ClaimInvalidated"} {
		t.Run(reason, func(t *testing.T) {
			c, r, v := existingMapping()
			r.App.Status = c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
			v.Cleaning, v.Invalidated = true, reason == "ClaimInvalidated"
			c.input.Old = c.db.Prior("edge")
			normal := c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
			r.Reason, r.OverLimit, r.Choices = "CapacityExceeded", true, nil
			c.input.Requests[0] = r
			c.invalidate(t.Context())
			full := c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
			want := api.Decision{Family: "IPv4", Protocol: "TCP", Eligible: "False", Reason: reason}
			for _, s := range []api.NATMappingStatus{normal, r.App.Status, full} {
				if len(s.Mappings) != 0 || len(s.Decisions) != 1 || s.Decisions[0] != want {
					t.Errorf("cleanup disclosed derived fields or lost reason: %v", s.Decisions)
				}
			}
			summarize(&full, r)
			if err := c.publishStatus(t.Context(), r.App, full); err != nil {
				t.Fatal(err)
			}
			c.Client = nil
			c.invalidate(t.Context())
		})
	}
}
