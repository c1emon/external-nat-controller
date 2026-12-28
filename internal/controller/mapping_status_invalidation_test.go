package controller

import (
	"reflect"
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestInvalidatePartialGatewayRevocation(t *testing.T) {
	for _, tc := range []string{"no journal", "rejected Create", "established", "summary only", "retained over limit"} {
		t.Run(tc, func(t *testing.T) {
			c, r, _ := existingMapping()
			first, second := api.GroupName("public"), api.GroupName("other")
			r.Gateway.Spec.ExternalIPGroups[0].Addresses = []api.Name{"203.0.113.10", "203.0.113.11"}
			r.Gateway.Spec.ExternalIPGroups = append(r.Gateway.Spec.ExternalIPGroups,
				api.ExternalIPGroup{Name: second, Family: "IPv4", Addresses: []api.Name{"203.0.113.12"}})
			r.Gateway.Status.ExternalIPGroups = append(r.Gateway.Status.ExternalIPGroups, api.GroupIdentity{Name: second, GroupID: "2"})
			r.App.Spec.Mappings[0].ExternalIPGroupRefs = &api.GroupRefs{IPv4: &first}
			port := intstr.FromInt(8443)
			r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{IPs: []api.Name{"192.0.2.2"},
				ExternalIPGroupRefs: &api.GroupRefs{IPv4: &second}, ExternalPorts: &port})
			limited := tc == "summary only" || tc == "retained over limit"
			if limited {
				r.Policy.Limit = 1
			}
			r.Resolve()
			c.input.Requests[0] = r
			f := &c.input.Facts
			f.Capabilities.Compatibility = "Full"
			if tc != "no journal" {
				f.Capabilities.Profiles = []gateway.Profile{{Family: "IPv4", Mode: "DNAT", AddressType: "Static", Protocol: "TCP",
					MultipleExternalEntries: []string{"Addresses"}}}
			}
			entries := make(map[string]*responsibility)
			reservations := map[string]reservationStatus{}
			for _, ch := range r.Choices {
				o := ch.Options[0]
				id := o.Mapping.MappingID
				f.Decisions[id] = "Allow"
				switch tc {
				case "rejected Create":
					o.Reservation = "Cooperative"
					entries[id] = &responsibility{Candidate: o, Rejection: "CapacityExceeded", ReservationUID: "bound"}
				case "established", "retained over limit":
					entries[id] = &responsibility{Candidate: o, Base: "1", Version: "2"}
				}
				reservations[id] = reservationStatus{}
			}
			c.db["a"].Entries = entries
			if len(entries) == 0 {
				c.db = nil
			}
			c.input.Old = c.db.Prior("edge")
			s := projectStatus(mapping.IndexRequest(r, c.input.Plans()), c.db, *f, true, reservations)
			for i := range s.Mappings {
				m := &s.Mappings[i]
				checked := "2026-01-02T00:00:00Z"
				if m.Index == 1 {
					checked = "2026-01-01T00:00:00Z"
				}
				m.Endpoints = []api.EndpointResult{{LastCheckedAt: checked}}
			}
			summarize(&s, r)
			if s.Summary.Listed+s.Summary.Unexpanded != 3 ||
				tc == "rejected Create" && (s.Decisions[0].ClaimState != "Reserved" || len(s.Mappings) != 0) ||
				tc == "no journal" && (s.Decisions[0].Reason != "UnsupportedProfile" || len(s.Mappings) != 0) {
				t.Fatal("missing initial public projection")
			}
			r.App.Status = s
			r.Gateway.Spec.Policies[0].AllowedExternalIPGroups = []string{string(second)}
			r.Resolve()
			if r.Reason != "" || r.Choices[0].Reason != "Denied" || r.LogicalCount != 2 {
				t.Fatal("expected a single visible denied slot")
			}
			for _, v := range entries {
				v.Cleaning = c.input.Invalid(r, v.prior())
			}
			c.input.Requests[0] = r
			c.invalidate(t.Context()) // no management call or complete publication
			got := r.App.Status
			if got.Summary == nil || got.Summary.Listed+got.Summary.Unexpanded != 2 || got.Summary.Listed != int64(len(got.Decisions)) {
				t.Fatal("revoked member count survived", got.Summary)
			}
			if !limited {
				want := r.Choices[0].Decision()
				want.Eligible = "False"
				if len(got.Decisions) != 2 || got.Decisions[0] != want {
					t.Fatal("revoked decision disclosed derived fields")
				}
			}
			if tc == "summary only" {
				if len(got.Decisions) != 0 || got.Summary.Unexpanded != 2 {
					t.Fatal("over-limit expansion disclosed")
				}
			} else if got.Decisions[len(got.Decisions)-1] != s.Decisions[2] {
				t.Fatal("unrelated decision changed")
			}
			if len(s.Mappings) > 0 && (!reflect.DeepEqual(got.Mappings, s.Mappings[2:]) || got.Summary.LastCheckedAt != "2026-01-01T00:00:00Z" || got.Summary.Attempted != 1) {
				t.Fatal("unrelated mapping lost or revoked evidence included")
			}
			c.Client = nil // already filtered, a second invalidation must not write
			c.invalidate(t.Context())
		})
	}
}

func TestStableCapacityInvalidation(t *testing.T) {
	for _, tc := range []string{"policy", "work budget", "byte budget", "variable width", "direct", "mixed", "retained mixed"} {
		t.Run(tc, func(t *testing.T) {
			c, r, _ := existingMapping()
			r.Policy.Limit = 1
			r.Gateway.Spec.ExternalIPGroups[0].Addresses = []api.Name{"203.0.113.10", "203.0.113.11", "203.0.113.12"}
			variable := tc == "variable width" || tc == "direct" || tc == "mixed" || tc == "retained mixed"
			if variable {
				r = dualSlots()
				r.Policy.Limit = 1
				r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP"}
				r.App.Spec.Mappings[0].Families = []api.Family{"IPv6"}
				r.Gateway.Spec.Policies[0].AllowedModes = []string{"DNAT", "Firewall"}
				r.Gateway.Spec.IPv6.Rules = append(r.Gateway.Spec.IPv6.Rules, api.IPv6Rule{CIDRs: []api.Name{"2600::/64"}, Mode: "Firewall"})
				r.Gateway.Spec.ExternalIPGroups[1].Addresses = []api.Name{"fd40::2", "fd40::3"}
				r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: "2600::40"})
				c.input.Facts.Capabilities = gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{
					{Family: "IPv6", Mode: "DNAT", AddressType: "Static", Protocol: "TCP"},
				}}
				if tc != "variable width" {
					r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP", "UDP"}
					udp := gateway.Profile{Family: "IPv6", Mode: "DNAT", AddressType: "Static", Protocol: "UDP"}
					if tc == "direct" {
						udp.Mode, udp.AddressType = "Firewall", "Direct"
					}
					c.input.Facts.Capabilities.Profiles = []gateway.Profile{
						{Family: "IPv6", Mode: "Firewall", AddressType: "Direct", Protocol: "TCP"}, udp,
					}
				}
			}
			if tc == "byte budget" {
				r.Policy.Limit = 10
			}
			r.Resolve()
			if tc == "byte budget" && r.Choices[0].Options[0].Mapping.MappingID < r.Choices[1].Options[0].Mapping.MappingID {
				slices.Reverse(r.Gateway.Spec.ExternalIPGroups[0].Addresses[:2])
				r.Resolve()
			}
			c.db["a"].Entries = map[string]*responsibility{}
			for i, ch := range r.Choices {
				for _, o := range ch.Options {
					id := o.Mapping.MappingID
					c.input.Facts.Decisions[id] = "Allow"
					if !variable || tc == "retained mixed" && o.Mapping.Protocol == "TCP" && o.Mapping.Mode == "Firewall" {
						c.db["a"].Entries[id] = &responsibility{Candidate: o, Cleaning: i == 0 && !variable, Base: "1", Version: "2"}
					}
				}
			}
			if tc == "work budget" {
				r.Reason = "CapacityExceeded"
				r.Choices = nil
				r.LogicalCount, r.CountLowerBound = mapping.MaxChoices+1, true
			}
			c.input.Gateway, c.input.Requests[0], c.input.Old = r.Gateway, r, c.db.Prior("edge")
			plans := c.input.Plans()
			projected := r.WithPlanCounts(plans)
			if tc == "byte budget" {
				projected.Reason, projected.OverLimit = "CapacityExceeded", true
			}
			s := projectStatus(mapping.IndexRequest(projected, plans), c.db, c.input.Facts, true, nil)
			summarize(&s, projected)
			if s.Reason != "CapacityExceeded" || !variable && !slices.ContainsFunc(s.Decisions, func(d api.Decision) bool { return d.Reason == "Cleaning" }) {
				t.Fatal("missing capacity or cleaning decision")
			}
			if tc == "variable width" && (!r.CountLowerBound || r.LogicalCount != 1 || s.Summary.LowerBound || s.Summary.Unexpanded != 2) {
				t.Fatal("missing post-selection DNAT expansion")
			}
			if tc == "direct" && (s.Summary.Unexpanded != 2 || s.Summary.LowerBound) ||
				tc == "mixed" && (projected.LogicalCount != 3 || !s.Summary.LowerBound || s.Summary.Unexpanded != 2) ||
				tc == "retained mixed" && (projected.LogicalCount != 3 || s.Summary.LowerBound || s.Summary.Listed != 1 || s.Summary.Unexpanded != 2) {
				t.Fatalf("inconsistent mixed width: count=%d summary=%+v", projected.LogicalCount, s.Summary)
			}
			if err := c.publishStatus(t.Context(), r.App, s); err != nil {
				t.Fatal(err)
			}
			c.Client = nil
			c.invalidate(t.Context()) // a full publication must already be stable
			if tc == "variable width" {
				r.Gateway.Spec.Policies[0].AllowedModes = []string{"Firewall"}
				r.Resolve()
				c.input.Requests[0], c.Client = r, statusSink{}
				c.invalidate(t.Context())
				if r.App.Status.Summary.Unexpanded != 1 {
					t.Fatal("retained a withdrawn DNAT group width")
				}
			}
		})
	}
}

func TestGatewayResizeDoesNotPublishReadyBeforeObservation(t *testing.T) {
	for _, shrink := range []bool{false, true} {
		c, r, _ := existingMapping()
		group := &r.Gateway.Spec.ExternalIPGroups[0]
		if shrink {
			group.Addresses = append(group.Addresses, "203.0.113.11")
		}
		r.Resolve()
		s := api.NATMappingStatus{ObservedGeneration: r.App.Generation}
		for i, ch := range r.Choices {
			d := ch.Decision()
			d.MappingID, d.Reason, d.Eligible = ch.Options[0].Mapping.MappingID, "Existing", "True"
			ep := api.EndpointResult{Eligible: "True", ConfigSynced: "True", Applied: "True", RuntimeVerified: "True",
				LastAppliedAt: "2026-01-01T00:00:00Z", LastCheckedAt: "2026-01-01T00:00:01Z"}
			if i > 0 {
				ep.RuntimeVerified = "False"
			}
			s.Decisions = append(s.Decisions, d)
			s.Mappings = append(s.Mappings, api.MappingResult{MappingID: d.MappingID, Eligible: d.Eligible,
				ConfigSynced: "True", Endpoints: []api.EndpointResult{ep}})
		}
		summarize(&s, r)
		if err := c.publishStatus(t.Context(), r.App, s); err != nil {
			t.Fatal(err)
		}
		if shrink {
			group.Addresses = group.Addresses[:1]
		} else {
			group.Addresses = append(group.Addresses, "203.0.113.11")
		}
		r.Resolve()
		c.input.Requests[0] = r
		c.invalidate(t.Context())
		got := r.App.Status
		if got.Summary.State != "Degraded" || got.Summary.Confirmed != 1 || got.Summary.Attempted != 1 ||
			got.Reason != "PendingVerification" || got.Conditions[0].Status == "True" || len(got.Mappings) != 1 {
			t.Fatalf("gateway change promoted stale Ready: shrink=%v summary=%+v", shrink, got.Summary)
		}
		c.Client = nil
		c.invalidate(t.Context())
	}
}
