package mapping

import (
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"slices"
	"testing"
)

func competition() Input {
	in := Input{Current: true, Facts: Facts{Revision: "10", Decisions: map[string]string{}}}
	for _, id := range []string{"a", "b"} {
		r := fixture()
		r.App.UID = types.UID(id)
		r.Gateway.Status.GatewayUID = "g"
		r.Gateway.Status.ConfirmedBy = "accepted"
		r.Resolve()
		in.Gateway = r.Gateway
		in.Requests = append(in.Requests, r)
		in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
	}
	return in
}
func prior(c Candidate) Prior {
	return Prior{Candidate: c, Intent: Intent{Mapping: c.Mapping, BaseRevision: "9", MappingVersion: "10"}}
}
func TestPlans(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		in := competition()
		a, b := in.Requests[0], in.Requests[1]
		if reverse {
			slices.Reverse(in.Requests)
		}
		for _, p := range in.Plans() {
			if p.Reason != "Conflict" {
				t.Fatal("first", p.Reason)
			}
		}
		id := b.Choices[0].Options[0].Mapping.MappingID
		in.Facts.Decisions[id] = "Unknown"
		for _, p := range in.Plans() {
			if p.Action == Add {
				t.Fatal("unknown")
			}
		}
		in.Facts.Decisions[id] = "Deny"
		if !slices.ContainsFunc(in.Plans(), func(p Plan) bool { return p.Action == Add && p.Owner.MappingUID == "a" }) {
			t.Fatal("deny")
		}
		old := prior(b.Choices[0].Options[0])
		old.Evidence.Phase = "Stopped"
		in.Old = []Prior{old}
		plans := in.Plans()
		if plans[0].Action != Keep || slices.ContainsFunc(plans, func(p Plan) bool { return p.Action == Add }) {
			t.Fatal("stopped")
		}
		b.Reason = "ReferenceDenied"
		in.Requests = []Request{a, b}
		plans = in.Plans()
		if plans[0].Action != Cleanup || plans[1].Action == Add || len(Public(b, plans).Decisions) > 0 {
			t.Fatal("revoke")
		}
		in.Old = nil
		in.Facts.Observation.Mappings = []gateway.Declaration{{Mapping: old.Mapping}}
		if in.Plans()[0].Action != Wait {
			t.Fatal("unowned")
		}
	}
}
func TestWholeApplication(t *testing.T) {
	in := competition()
	in.Requests = in.Requests[:1]
	r := &in.Requests[0]
	a := r.Choices[0].Options[0]
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, r.App.Spec.Mappings[0])
	r.Resolve()
	for _, p := range in.Plans() {
		if p.Reason != "Duplicate" {
			t.Fatal(p.Reason)
		}
	}
	in.Old = []Prior{prior(a)}
	plans := in.Plans()
	if plans[0].Action != Keep || plans[2].Reason != "Duplicate" {
		t.Fatal("original")
	}
	v := intstr.FromString("80,81")
	r.App.Spec.Mappings[0].ServicePorts = &v
	r.Resolve()
	if in.Plans()[0].Action != Keep {
		t.Fatal("remaining declaration")
	}
	r.App.Spec.Mappings = r.App.Spec.Mappings[:1]
	r.Resolve()
	if in.Plans()[0].Action != Cleanup {
		t.Fatal("withdrawal")
	}
	r.App.Spec.Mappings[0].ServicePorts = nil
	r.Service.UID = "new"
	r.Resolve()
	in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
	plans = in.Plans()
	if plans[0].Action != Cleanup || plans[1].Reason != "CleanupPending" {
		t.Fatal("replacement")
	}
}

func TestSourceOnlyBreaksEquivalentTies(t *testing.T) {
	in := competition()
	in.Requests = in.Requests[:1]
	r := &in.Requests[0]
	duplicate := r.App.Spec.Mappings[0]
	duplicate.Name = "copy"
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, duplicate)
	r.Resolve()
	c := r.Choices[0].Options[0]
	if r.Choices[1].Options[0] != c || r.Choices[0].Source == r.Choices[1].Source {
		t.Fatal("declaration name changed the candidate or lost the attribution")
	}
	in.Old = []Prior{prior(c)}
	in.Old[0].Evidence.Phase = "Stopped"
	// Deliberately give one otherwise identical option a failing result.
	// Even an exact hint cannot transfer eligibility to that display row.
	r.Choices[1].Options[0].PortError = true
	for _, source := range []string{"", r.Choices[0].Source, r.Choices[1].Source} {
		in.Old[0].Source = source
		for range 2 {
			plans, requests := in.PlanRequests(nil)
			p := requests[c.Owner.MappingUID].ByID[c.Mapping.MappingID]
			if plans[0].Action != Keep || plans[0].Evidence.Phase != "Stopped" || p == nil || !p.Selected || p.Candidate != c || p.Reason != "Existing" {
				t.Fatal("a display hint changed operational selection")
			}
			slices.Reverse(r.Choices)
		}
	}
}

func TestSharedEndpoint(t *testing.T) {
	in := competition()
	r := &in.Requests[1]
	v := intstr.FromInt(9443)
	r.App.Spec.Mappings[0].ExternalPorts = &v
	r.Resolve()
	in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
	for _, p := range in.Plans() {
		if p.Reason != "Conflict" {
			t.Fatal("shared endpoint")
		}
	}
}

func TestIndependentReplacement(t *testing.T) {
	in := competition()
	in.Requests = in.Requests[:1]
	r := &in.Requests[0]
	old := prior(r.Choices[0].Options[0])
	in.Old = []Prior{old}
	r.Policy.Families = append(r.Policy.Families, "IPv6")
	r.Service.Spec.Ports[0].Port = 80
	v := intstr.FromInt(8080)
	r.App.Spec.Mappings[0].ExternalPorts = &v
	r.Resolve()
	in.Facts.Decisions[r.Choices[0].Options[0].Mapping.MappingID] = "Allow"
	plans := in.Plans()
	if plans[0].Action != Cleanup || plans[1].Action != Add {
		t.Fatal("independent")
	}
	other := old.Mapping
	other.TargetPort = 123
	in.Facts.Observation.Mappings = []gateway.Declaration{{Mapping: other}}
	if in.Plans()[0].Reason != "OwnershipUnknown" {
		t.Fatal("conflicting declaration")
	}
	in.Facts.Observation.Mappings = nil
	in.Gateway.Status.ExternalIPGroups = nil
	if in.Plans()[0].Action == Cleanup {
		t.Fatal("unknown group identity")
	}
}
func TestUncertainCompetitors(t *testing.T) {
	for _, reason := range []string{"ServiceUnknown", "DependencyUnknown", "WaitingService", "ReferenceDenied"} {
		in := competition()
		in.Requests[1].Reason = reason
		in.Requests[1].Choices = nil
		if got := in.Plans()[0].Action == Add; got != (reason == "WaitingService" || reason == "ReferenceDenied") {
			t.Fatal(reason)
		}
	}
	in := competition()
	in.Requests = in.Requests[:1]
	m := in.Requests[0].Choices[0].Options[0].Mapping
	dev := gateway.Deviation{Address: &m.ExternalAddress, ExternalPort: &m.ExternalPort, TargetAddress: &m.TargetAddress, TargetPort: &m.TargetPort, Withdrawal: "Unknown"}
	in.Facts.Observation.Risks = []gateway.Risk{{Scope: "Mappings", MappingIDs: []string{"other"}, Deviations: []gateway.Deviation{dev}}}
	if in.Plans()[0].Action == Add {
		t.Fatal("risk")
	}
	in.Facts.Observation.Risks = nil
	in.Facts.Observation.Mappings = []gateway.Declaration{{Deviations: []gateway.Deviation{dev}}}
	if in.Plans()[0].Action == Add {
		t.Fatal("deviation")
	}
	m.TargetAddress = "192.0.2.44"
	m.ExternalPort = 9999
	if in.Plans()[0].Action != Add {
		t.Fatal("unrelated deviation")
	}
	if CompleteCoverage(gateway.Coverage{Declarations: true, Runtime: true, Risks: true, Reasons: []string{"NewReason"}}) {
		t.Fatal("unknown reason")
	}
}

func TestPriorAndCandidateOrder(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		in := competition()
		owner := in.Requests[0].Choices[0].Options[0]
		pending := prior(owner)
		pending.Pending = true
		in.Old = []Prior{pending}
		if reverse {
			slices.Reverse(in.Requests)
		}
		plans := in.Plans()
		if len(plans) != 3 || plans[0].Index != -1 || plans[0].Reason != "OperationUnknown" || plans[0].Action != Wait {
			t.Fatal("missing pending responsibility")
		}
		for i, p := range plans[1:] {
			if p.Index != 0 || p.Owner.MappingUID != string(in.Requests[i].App.UID) || p.Action != Wait {
				t.Fatal("unexpected result order or action")
			}
			if p.Owner.MappingUID == owner.Owner.MappingUID {
				if p.Reason != "Existing" {
					t.Fatal("owner lost priority")
				}
			} else if p.Reason != "Conflict" || !slices.Equal(p.Depends, []string{owner.Mapping.MappingID}) {
				t.Fatal("competitor lost pending dependency")
			}
		}
		in.Facts.Decisions[owner.Mapping.MappingID] = "Unknown"
		plans = in.Plans()
		for _, p := range plans[1:] {
			if p.Action == Add {
				t.Fatal("unknown displaced prior")
			}
			if p.Owner.MappingUID == owner.Owner.MappingUID && (p.Reason != "Unknown" || p.Mapping.MappingID != owner.Mapping.MappingID) {
				t.Fatal("lost identity for status")
			}
		}
	}
}

func TestDuplicateDoesNotWinOrBlockIndependentContender(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		in := competition()
		a := &in.Requests[0]
		a.Choices = append(a.Choices, a.Choices[0])
		a.Choices[1].Index = 1
		a.App.Spec.Mappings = append(a.App.Spec.Mappings, a.App.Spec.Mappings[0])
		if reverse {
			slices.Reverse(in.Requests)
		}
		plans := in.Plans()
		if len(plans) != 3 {
			t.Fatal("unexpected plan count")
		}
		for _, p := range plans {
			if p.Owner.MappingUID == "a" {
				if p.Reason != "Duplicate" || p.Action != Wait {
					t.Fatal("duplicate admitted")
				}
			} else if p.Action != Add {
				t.Fatal("duplicate influenced the other applicant")
			}
		}
	}
}

func TestHeldAlternativeDoesNotBlockSelectedCandidate(t *testing.T) {
	in := competition()
	held := in.Requests[0].Choices[0].Options[0]
	in.Old = []Prior{prior(held)}
	choice := &in.Requests[1].Choices[0]
	other := choice.Options[0]
	other.Mapping.MappingID = ""
	other.Mapping.TargetAddress = "192.0.2.88"
	other.Mapping.ExternalPort = 9443
	m, err := Identify(other.Owner, other.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	other.Mapping = m
	choice.Options = append(choice.Options, other)
	in.Facts.Decisions[m.MappingID] = "Allow"
	for range 2 {
		plans := in.Plans()
		if len(plans) != 3 || plans[2].Action != Add || plans[2].Mapping.MappingID != m.MappingID || !slices.Contains(plans[2].Depends, held.Mapping.MappingID) {
			t.Fatal("held alternative blocked the independent choice or lost its dependency")
		}
		slices.Reverse(choice.Options)
	}
}

func TestPriorRuntimeUsesFilteredSelection(t *testing.T) {
	in := competition()
	held := in.Requests[0].Choices[0].Options[0]
	r := &in.Requests[1]
	port := intstr.FromInt(9443)
	r.App.Spec.Mappings[0].ExternalPorts = &port
	lb := &r.Service.Status.LoadBalancer
	lb.Ingress = append(lb.Ingress, core.LoadBalancerIngress{IP: "192.0.2.2"})
	r.Resolve()
	for _, o := range r.Choices[0].Options {
		in.Facts.Decisions[o.Mapping.MappingID] = "Allow"
	}
	chosen := r.Choices[0].Options[1]
	in.Old = []Prior{prior(chosen), prior(held)}
	_, obs := view()
	d := &obs.Mappings[0]
	d.Mapping, d.MappingVersion = chosen.Mapping, "10"
	d.Endpoints[0].Address = chosen.Mapping.ExternalAddress
	in.Facts.Revision, in.Facts.Observation = *obs.Revision, obs

	check := func(want Fact) {
		t.Helper()
		p := in.Plans()[0]
		if p.Action != Keep || len(p.Evidence.Entries) != 1 {
			t.Fatalf("prior action=%s entries=%d", p.Action, len(p.Evidence.Entries))
		}
		for _, e := range p.Evidence.Entries {
			if e.Runtime != want || (want == Unknown && !e.CheckedAt.IsZero()) {
				t.Errorf("runtime=%v checked=%v", e.Runtime, !e.CheckedAt.IsZero())
			}
		}
	}
	check(Yes)
	r.Choices = append(r.Choices, r.Choices[0])
	check(Yes)
	r.Choices = r.Choices[:1]
	r.Choices[0].Options[1].PortError = true
	check(Unknown)
	r.Choices[0].Options[1].PortError = false
	in.Old = in.Old[:1]
	check(Unknown)
}
