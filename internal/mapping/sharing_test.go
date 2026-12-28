package mapping

import (
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"k8s.io/apimachinery/pkg/types"
)

func sharingInput(flags ...string) Input {
	r := multiAddressRequest()
	return Input{Current: true, Gateway: r.Gateway, Facts: Facts{Revision: "10", Decisions: map[string]string{},
		Capabilities: gateway.Capabilities{Compatibility: "Full", Profiles: []gateway.Profile{
			{Family: "IPv4", Mode: "DNAT", AddressType: "Static", Protocol: "TCP", MultipleExternalEntries: flags},
		}}}}
}

func addRequest(t *testing.T, in *Input, uid, addr, external string) Candidate {
	t.Helper()
	r := fixture()
	r.Gateway = in.Gateway
	r.App.UID = types.UID(uid)
	name := api.GroupName("public")
	if addr == "203.0.113.11" {
		name = "other"
	}
	in.Gateway.Spec.ExternalIPGroups = []api.ExternalIPGroup{
		{Name: "public", Family: "IPv4", Default: true, Addresses: []api.Name{"203.0.113.10"}},
		{Name: "other", Family: "IPv4", Addresses: []api.Name{"203.0.113.11"}},
	}
	in.Gateway.Status.ExternalIPGroups = []api.GroupIdentity{{Name: "public", GroupID: "1"}, {Name: "other", GroupID: "2"}}
	r.App.Spec.Mappings[0] = api.MappingGroup{ExternalPorts: portList(external), ExternalIPGroupRefs: &api.GroupRefs{IPv4: &name}}
	r.Resolve()
	c := r.Choices[0].Options[0]
	if c.Mapping.ExternalAddress != addr {
		t.Fatal("bad static test address")
	}
	in.Requests = append(in.Requests, r)
	in.Facts.Decisions[c.Mapping.MappingID] = "Allow"
	return c
}

func TestWholeEndpointSharing(t *testing.T) {
	const x, y = "203.0.113.10", "203.0.113.11"
	for _, tc := range []struct {
		name                    string
		profile                 []string
		ports, addresses, allow bool
	}{
		{"default", nil, true, false, false},
		{"addresses", []string{"Addresses"}, false, true, true},
		{"ports", []string{"Ports"}, true, false, true},
		{"wrong-axis", []string{"Ports"}, false, true, false},
		{"combined-addresses", []string{"Combined"}, false, true, true},
		{"combined-ports", []string{"Combined"}, true, false, true},
		{"mixed", []string{"Combined"}, true, true, true},
		{"separate", []string{"Addresses", "Ports"}, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sharingInput(tc.profile...)
			addRequest(t, &in, "a", x, "8443")
			if tc.ports {
				addRequest(t, &in, "b", x, "9443")
			}
			if tc.addresses {
				addRequest(t, &in, "c", y, "8443")
			}
			// Combined on another row cannot change the exact profile.
			in.Facts.Capabilities.Profiles = append(in.Facts.Capabilities.Profiles, gateway.Profile{Family: "IPv4", Mode: "DNAT", AddressType: "Static", Protocol: "UDP", MultipleExternalEntries: []string{"Combined"}})
			for range 2 {
				for _, p := range in.Plans() {
					if (p.Action == Add) != tc.allow || !tc.allow && p.Reason != "Conflict" {
						t.Fatalf("unexpected arbitration %s %s", p.Action, p.Reason)
					}
				}
				slices.Reverse(in.Requests)
			}
		})
	}
}

func TestSharedExternalKeyAndInvalidApplicants(t *testing.T) {
	const addr = "203.0.113.10"
	in := sharingInput("Ports")
	addRequest(t, &in, "a", addr, "8443")
	b := addRequest(t, &in, "b", addr, "8443")
	addRequest(t, &in, "c", addr, "9443")
	in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = nil
	for range 2 {
		for _, p := range in.Plans() {
			if p.Reason != "Conflict" || p.Action == Add {
				t.Fatal("a first-time ingress conflict freed the target for another contender")
			}
		}
		slices.Reverse(in.Requests)
	}
	in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = []string{"Ports"}
	for _, why := range []string{"Allow", "Deny", "Unknown"} {
		in.Facts.Decisions[b.Mapping.MappingID] = why
		plans := in.Plans()
		if plans[2].Action != Add || (plans[0].Action == Add) != (why == "Deny") || plans[1].Action == Add {
			t.Fatal("a repeated public socket won or blocked an independent port", why)
		}
	}
	r := &in.Requests[1]
	r.App.Spec.Mappings[0].ExternalPorts = portList("10443")
	r.Service.UID = "another-service"
	r.Resolve()
	id := r.Choices[0].Options[0].Mapping.MappingID
	for _, decision := range []string{"Allow", "Unknown", "Deny"} {
		in.Facts.Decisions[id] = decision
		plans := in.Plans()
		if (plans[0].Action == Add) != (decision == "Deny") || plans[1].Action == Add || (plans[2].Action == Add) != (decision == "Deny") {
			t.Fatal("shared a target across Service UIDs or let an invalid contender block it", decision)
		}
	}
}

func TestCapacityBeforeArbitration(t *testing.T) {
	in := sharingInput("Ports")
	const address = "203.0.113.10"
	a := addRequest(t, &in, "a", address, "8443")
	b := addRequest(t, &in, "b", address, "8443")
	c := addRequest(t, &in, "c", address, "9443")
	for _, decision := range []string{"Allow", "Unknown"} {
		in.Facts.Decisions[b.Mapping.MappingID] = decision
		checks := map[string]int{}
		ordered, byUID := in.PlanRequests(func(q RequestPlan) bool {
			uid := string(q.App.UID)
			checks[uid]++
			return uid != "b"
		})
		for _, candidate := range []Candidate{a, c} {
			uid := candidate.Owner.MappingUID
			q := byUID[uid]
			p := q.ByID[candidate.Mapping.MappingID]
			if checks[uid] != 1 || len(q.Rows) != 1 || p != &q.Rows[0] || p.Action != Add {
				t.Fatal("ineligible applicant blocked a peer or left a stale index")
			}
		}
		if checks["b"] != 1 || !byUID["b"].OverLimit || byUID["b"].Rows[0].Action == Add ||
			len(ordered) != 3 || ordered[0].Action != Add || ordered[2].Action != Add {
			t.Fatal("capacity decision was not shared with arbitration")
		}
		// Capacity is scoped to that pass; the next one must again
		// respect a conflict or an undecided rival.
		_, next := in.PlanRequests(nil)
		if next["a"].Rows[0].Action == Add || next["b"].Rows[0].Action == Add {
			t.Fatal("lost cross-application conflict on the next pass")
		}
		slices.Reverse(in.Requests)
	}
}

func TestSharedPriorAndLossOfCapability(t *testing.T) {
	const x, y = "203.0.113.10", "203.0.113.11"
	in := sharingInput("Addresses", "Ports")
	a := addRequest(t, &in, "a", x, "8443")
	b := addRequest(t, &in, "b", x, "9443")
	addRequest(t, &in, "c", y, "8443")
	in.Old = []Prior{prior(a), prior(b)}
	for i := range in.Old {
		in.Old[i].ReservationUID = "claim"
	}
	check := func(existing bool, last string) {
		t.Helper()
		plans := in.Plans()
		for i := 0; i < 2; i++ {
			if plans[i].Action != Keep || plans[i+2].Selected != existing || (plans[i+2].Reason == "Existing") != existing {
				t.Fatalf("lost or wrongly requalified prior %d with plan %s / %s", i, plans[i].Action, plans[i+2].Reason)
			}
		}
		if plans[4].Reason != last {
			t.Fatalf("expected %s, got %s", last, plans[4].Reason)
		}
	}
	check(true, "Conflict") // two pure flags cannot be combined
	in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = []string{"Combined"}
	check(true, "PendingProtection")
	in.Old[1].ReservationUID = "other"
	check(false, "Conflict")
	in.Old[1].ReservationUID = ""
	check(false, "Conflict")
	in.Old[1].ReservationUID = "claim"
	in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = nil
	check(false, "Conflict")
	in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = []string{"Combined"}
	in.Old[1].Pending = true
	if p := in.Plans(); p[1].Action != Wait || p[4].Action == Add {
		t.Fatal("ignored a pending write")
	}
	in.Old[1].Pending = false
	in.Old[1].Cleaning = true
	if p := in.Plans(); p[0].Action != Keep || p[1].Action != Cleanup || p[2].Reason != "Existing" || p[4].Action == Add {
		t.Fatal("independent withdrawal displaced the surviving entry or admitted an early replacement")
	}
	in.Old = in.Old[:1]
	in.Requests = append(in.Requests[:1], in.Requests[2])
	if p := in.Plans(); p[0].Action != Keep || p[1].Reason != "Existing" || p[2].Action != Add {
		t.Fatal("failed to expand after verified cleanup")
	}
}

func TestAddressesWithinOneRequest(t *testing.T) {
	r := multiAddressRequest()
	in := sharingInput("Addresses")
	in.Gateway = r.Gateway
	in.Requests = []Request{r}
	a, b := r.Choices[0].Options[0], r.Choices[1].Options[0]
	in.Facts.Decisions[a.Mapping.MappingID] = "Allow"
	in.Facts.Decisions[b.Mapping.MappingID] = "Allow"
	if p := in.Plans(); p[0].Action != Add || p[1].Action != Add {
		t.Fatal("compatible static members did not share")
	}
	in.Old = []Prior{prior(a)}
	in.Old[0].ReservationUID = "claim"
	if p := in.Plans(); p[0].Action != Keep || p[1].Reason != "Existing" || p[2].Action != Add {
		t.Fatal("an established address blocked a compatible member")
	}
	in.Old = nil
	in.Facts.Decisions[b.Mapping.MappingID] = "Unknown"
	if p := in.Plans(); p[0].Action != Add || p[1].Action != Wait {
		t.Fatal("independent unknown member blocked an allowed address")
	}
	in.Facts.Capabilities.Profiles[0].MultipleExternalEntries = nil
	if p := in.Plans(); p[0].Reason != "Unknown" || p[1].Action != Wait {
		t.Fatal("unknown competitor bypassed the single-entry default")
	}
	in.Facts.Decisions[b.Mapping.MappingID] = "Deny"
	if p := in.Plans(); p[0].Action != Add || p[1].Reason != "Denied" {
		t.Fatal("rejected member blocked a valid address")
	}
}
