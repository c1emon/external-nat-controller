package mapping

import (
	"external-nat.clemon.icu/controller/internal/gateway"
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
