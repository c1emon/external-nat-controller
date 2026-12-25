package mapping

import (
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
)

func identity() (Owner, gateway.Mapping) {
	return Owner{"app", "edge", "service", "", "group-uid"}, gateway.Mapping{Interface: "wan", Mode: "DNAT", Family: "IPv6", AddressType: "Static", ExternalAddress: "2001:db8::2", TargetAddress: "fd00::1", Protocol: "TCP", TargetPort: 443, ExternalPort: 8443}
}
func TestIdentity(t *testing.T) {
	owner, m := identity()
	first, err := Identify(owner, m)
	if err != nil {
		t.Fatal(err)
	}
	m.Metadata = &gateway.Metadata{Description: "renamed"}
	m.ExternalAddress = "2001:0db8::2"
	m.TargetPort, err = Port("443")
	next, e := Identify(owner, m)
	if err != nil || e != nil || next.MappingID != first.MappingID {
		t.Fatal("unstable identity")
	}
	for _, p := range []string{"65536", "-1", "0", "443.0", "80,81"} {
		if _, err := Port(p); err == nil {
			t.Fatal(p)
		}
	}
	for _, change := range []func(*Owner, *gateway.Mapping){
		func(o *Owner, m *gateway.Mapping) { o.MappingUID += "2" },
		func(o *Owner, m *gateway.Mapping) { o.ServiceUID += "2" },
		func(o *Owner, m *gateway.Mapping) { o.GatewayUID += "2" },
		func(o *Owner, m *gateway.Mapping) { o.GroupID += "2" },
		func(o *Owner, m *gateway.Mapping) { o.Class = "class" },
		func(o *Owner, m *gateway.Mapping) { m.ExternalAddress = "2001:db8::3" },
		func(o *Owner, m *gateway.Mapping) { m.ExternalPort++ },
	} {
		o, n := owner, m
		change(&o, &n)
		got, err := Identify(o, n)
		if err != nil || got.MappingID == first.MappingID {
			t.Fatal("reused identity", err)
		}
	}
	owner.GroupID = ""
	if _, err := Identify(owner, m); err == nil {
		t.Fatal("missing group")
	}
}

func view() (Intent, gateway.Observation) {
	owner, m := identity()
	m.AddressType = "Dynamic"
	m.ExternalAddress = ""
	m, _ = Identify(owner, m)
	now := time.Unix(10, 0)
	ep := gateway.Endpoint{Address: "2001:db8::1", Category: "GlobalUnicast", EndpointVersion: "12", Commit: gateway.Commit{Result: "Succeeded", AppliedAt: &now}, Runtime: gateway.Runtime{Result: "Match", CheckedAt: &now}}
	rev := "99"
	disabled := false
	return Intent{m, "9", ""}, gateway.Observation{
		Header:     gateway.Header{APIVersion: "v1", Revision: &rev},
		Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: &disabled, Retiring: &disabled},
		Mappings:   []gateway.Declaration{{Mapping: m, BaseRevision: "9", MappingVersion: "12", Phase: "Active", Endpoints: []gateway.Endpoint{ep}}},
	}
}
func TestRecovery(t *testing.T) {
	in, o := view()
	first := Inspect(in, o, nil)
	if first.Accepted != Yes || len(first.Entries) != 1 || first.Uncertain {
		t.Fatal(first)
	}
	var k EndpointKey
	for k = range first.Entries {
	}
	old := first.Entries[k]
	if old.Commit != Yes || old.Runtime != Yes || old.AppliedAt.Unix() != 10 {
		t.Fatal(old)
	}
	later := time.Unix(20, 0)
	ep := &o.Mappings[0].Endpoints[0]
	ep.Commit.AppliedAt = &later
	if got := Inspect(in, o, &first).Entries[k]; got.Commit != Unknown || got.AppliedAt != old.AppliedAt {
		t.Fatal(got)
	}
	ep.EndpointVersion = "13"
	k.EndpointVersion = "13"
	if got := Inspect(in, o, &first).Entries[k]; got.AppliedAt != later {
		t.Fatal(got)
	}
	ep.Address = "2001:db8::2"
	if got := Inspect(in, o, nil); got.Accepted != Yes || got.MappingVersion != "12" {
		t.Fatal(got)
	}
	o.Mappings[0].Endpoints = nil
	if got := Inspect(in, o, nil); got.Accepted != Yes || len(got.Entries) != 0 {
		t.Fatal(got)
	}
	for _, change := range []func(*Intent){
		func(i *Intent) { i.BaseRevision = "8" }, func(i *Intent) { i.MappingVersion = "13" }, func(i *Intent) { i.Mapping.TargetPort++ },
	} {
		bad := in
		change(&bad)
		if Inspect(bad, o, nil).Accepted != Unknown {
			t.Fatal("misattributed")
		}
	}
}
func TestScope(t *testing.T) {
	in, o := view()
	o.Risks = []gateway.Risk{{Scope: "Mappings", MappingIDs: []string{"other"}, Reason: "PendingOperation"}}
	if Inspect(in, o, nil).Uncertain {
		t.Fatal("unrelated risk")
	}
	o.Risks[0].MappingIDs = []string{in.Mapping.MappingID}
	if got := Inspect(in, o, nil); !got.Uncertain || got.Accepted != Yes {
		t.Fatal(got)
	}
	o.Mappings = nil
	cleared := func() bool { return Withdrawn(in.Mapping, "9", o, true) }
	if cleared() {
		t.Fatal("related risk")
	}
	o.Risks = nil
	o.Coverage.Runtime = false
	if cleared() {
		t.Fatal("partial view")
	}
	o.Coverage.Runtime = true
	if !cleared() || Withdrawn(in.Mapping, "99", o, true) || Withdrawn(in.Mapping, "9", o, false) {
		t.Fatal("late write")
	}
}

func TestContraryEvidence(t *testing.T) {
	in, o := view()
	o.Coverage.Runtime = false
	o.Mappings[0].Endpoints[0].Runtime.Result = "Missing"
	got := Inspect(in, o, nil)
	if len(got.Entries) != 1 {
		t.Fatal(got)
	}
	for _, e := range got.Entries {
		if e.Commit != No || e.Runtime != No || e.AppliedAt.IsZero() || !e.CheckedAt.IsZero() {
			t.Fatal(e)
		}
	}
	in, o = view()
	o.Mappings[0].Deviations = []gateway.Deviation{{Withdrawal: "Pending"}}
	got = Inspect(in, o, nil)
	if !got.Uncertain || len(got.Entries) != 1 {
		t.Fatal(got)
	}
	for _, e := range got.Entries {
		if e.Commit != Unknown || !e.CheckedAt.IsZero() {
			t.Fatal(e)
		}
	}
	o.Mappings = nil
	*o.Revision = "10"
	in.MappingVersion = "12"
	if got := Inspect(in, o, nil); got.Accepted != Unknown || !got.Uncertain {
		t.Fatal(got)
	}
}

func TestSameVersionRecovery(t *testing.T) {
	for _, negative := range []string{"Missing", "Mismatch"} {
		t.Run(negative, func(t *testing.T) {
			in, o := view()
			ep := &o.Mappings[0].Endpoints[0]
			first := Inspect(in, o, nil)
			var k EndpointKey
			for k = range first.Entries {
			}
			prev := first
			for _, step := range []struct {
				result          string
				sec             int64
				complete        bool
				commit, runtime Fact
			}{
				{negative, 20, true, No, No},
				{"Unknown", 0, true, No, Unknown},
				{"Match", 21, false, No, Unknown},
				{"Match", 15, true, No, Unknown},
				{"Match", 20, true, No, Unknown},
				{"Match", 30, true, Yes, Yes},
			} {
				ep.Runtime.Result = step.result
				ep.Runtime.CheckedAt = nil
				if step.sec != 0 {
					at := time.Unix(step.sec, 0)
					ep.Runtime.CheckedAt = &at
				}
				o.Coverage.Runtime = step.complete
				got := Inspect(in, o, &prev)
				e := got.Entries[k]
				wantTime := int64(10)
				if step.commit == Yes {
					wantTime = 30
				}
				if e.Commit != step.commit || e.Runtime != step.runtime || e.AppliedAt.Unix() != 10 || e.CheckedAt.Unix() != wantTime {
					t.Fatalf("%+v: %+v", step, e)
				}
				prev = got
				if step.result == negative {
					partial := o
					partial.Coverage.Declarations = false
					partial.Mappings = nil
					prev = Inspect(in, partial, &prev)
					if !prev.Uncertain || len(prev.Entries) != 0 {
						t.Fatal("stale display after partial read")
					}
				}
			}
		})
	}
}

func TestDiagnosticScope(t *testing.T) {
	for _, scope := range []string{"coverage", "declaration", "endpoint", "before-commit"} {
		t.Run(scope, func(t *testing.T) {
			in, o := view()
			d := &o.Mappings[0]
			other := d.Endpoints[0]
			other.Address = "2001:db8::2"
			d.Endpoints = append(d.Endpoints, other)
			future := []string{"FutureFault"}
			switch scope {
			case "coverage":
				o.Coverage.Reasons = future
			case "declaration":
				d.Reasons = future
			case "endpoint":
				d.Endpoints[0].Reasons = future
			case "before-commit":
				early := time.Unix(9, 0)
				d.Endpoints[0].Runtime.CheckedAt = &early
			}
			got := Inspect(in, o, nil)
			if !got.Uncertain || len(got.Entries) != 2 {
				t.Fatal(got)
			}
			for key, e := range got.Entries {
				if key.Address.String() == other.Address && (scope == "endpoint" || scope == "before-commit") {
					if e.Commit != Yes || e.Runtime != Yes {
						t.Fatal("unrelated endpoint", e)
					}
				} else if e.Runtime == Yes || !e.CheckedAt.IsZero() || scope != "before-commit" && e.Commit == Yes {
					t.Fatal("invalid success", e)
				}
			}
		})
	}
	in, o := view()
	o.Mappings = nil
	o.Coverage.Reasons = []string{"FutureFault"}
	if Withdrawn(in.Mapping, "9", o, true) || Inspect(in, o, nil).Accepted != Unknown {
		t.Fatal("unknown coverage cleared responsibility")
	}
}
