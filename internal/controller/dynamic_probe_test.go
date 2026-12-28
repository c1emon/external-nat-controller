package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/api/meta"
)

type staleCheckReader struct {
	*snapshotReader
}

func (staleCheckReader) Check(context.Context, g.CheckRequest) (g.Checks, error) {
	return g.Checks{}, g.ErrProtocol
}

func TestDynamicDiscoveryAndAdmission(t *testing.T) {
	req := dualSlots()
	gw := req.Gateway
	group := &gw.Spec.ExternalIPGroups[1]
	group.Mode, group.Addresses = "Dynamic", nil
	req.Resolve()
	rev, no := "10", false
	now := time.Now().UTC()
	r := &snapshotReader{
		familyReader: familyReader{Header: g.Header{Revision: &rev}, Protection: g.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no}, calls: map[string]int{}},
		v6: g.Snapshot{Query: g.Query{Interface: "wan", Family: "IPv6"}, State: "NotReady", Reasons: []string{"AddressStabilizing"},
			Addresses: []g.Address{{Address: "2600:0::B", Category: "GlobalUnicast", State: "Stabilizing"}}, ObservedAt: &now},
	}
	for _, ch := range req.Choices {
		m := ch.Options[0].Mapping
		r.profiles = append(r.profiles, g.Profile{Family: m.Family, Protocol: m.Protocol, Mode: m.Mode, AddressType: m.AddressType})
	}
	management(gw, probe(t.Context(), r, nil))
	if len(gw.Status.Interfaces) != 2 || r.calls["enumerate"] != 1 {
		t.Fatal("discovery requires no mapping or prior target")
	}
	row := gw.Status.Interfaces[1]
	if row.Stale || row.State != "NotReady" || len(row.Addresses) != 1 || row.Addresses[0].Address != "2600::b" ||
		row.Addresses[0].State != "Stabilizing" || row.ObservedAt != now.Format(time.RFC3339Nano) || len(row.Reasons) != 1 {
		t.Fatal("missing normalized interface diagnostics")
	}
	in := mapping.Input{Gateway: gw, Requests: []mapping.Request{req}, Current: true}
	for _, state := range []string{"NotReady", "Unknown"} {
		r.v6.State = state
		if state == "Unknown" {
			r.v6.Addresses, r.v6.ObservedAt, r.v6.Reasons = nil, nil, []string{"ObservationFailed", "private text"}
		}
		in.Facts = probe(t.Context(), r, in.Requests)
		management(gw, in.Facts)
		plans, requests := in.PlanRequests(nil)
		if len(in.Facts.Decisions) != 4 || len(plans) != 4 {
			t.Fatal("address readiness prevented logical checks", state)
		}
		for _, p := range plans {
			if !eligible(requests[string(req.App.UID)], &responsibility{Candidate: p.Candidate}, in.Facts, true) {
				t.Fatal("logical admission blocked", state, p.Reason)
			}
		}
		data, err := json.Marshal(mapping.Public(req, plans))
		if err != nil || strings.Contains(strings.ToLower(string(data)), "2600:") {
			t.Fatal("discovery candidate leaked into application status")
		}
	}
	row = gw.Status.Interfaces[1]
	if row.State != "Unknown" || !row.Stale || row.ObservedAt != now.Format(time.RFC3339Nano) || len(row.Addresses) != 1 ||
		len(row.Reasons) != 1 || row.Reasons[0] != "ObservationFailed" {
		t.Fatal("uncertain snapshot discarded or refreshed a stale address")
	}
	stale := probe(t.Context(), staleCheckReader{r}, in.Requests)
	if !stale.InvalidatedRead || stale.Revision != "" || len(stale.Decisions) != 0 {
		t.Fatal("check revision mismatch left earlier observation usable for cleanup")
	}
	r.changed = "IPv6"
	bad := probe(t.Context(), r, in.Requests)
	management(gw, bad)
	if !bad.InvalidatedRead || len(bad.Decisions) > 0 || !gw.Status.Interfaces[0].Stale {
		t.Fatal("mixed revisions left usable interface or decision evidence")
	}
	management(gw, mapping.Facts{Capabilities: g.Capabilities{Compatibility: "Full"}, Reason: "PermissionDenied"})
	if len(gw.Status.Interfaces) > 0 {
		t.Fatal("removed read authorization retained addresses")
	}
}

func TestDynamicPreparedListeners(t *testing.T) {
	r := dualSlots()
	for i := range r.Gateway.Spec.ExternalIPGroups {
		group := &r.Gateway.Spec.ExternalIPGroups[i]
		group.Mode, group.Addresses = "Dynamic", nil
	}
	r.Resolve()
	old := &responsibility{Candidate: r.Choices[0].Options[0]}
	db := inventory{"a": {journal: journal{Entries: map[string]*responsibility{old.Mapping.MappingID: old}}}}
	for i, ch := range r.Choices {
		other := ch.Options[0]
		other.Owner.MappingUID = "b"
		other.Mapping.MappingID = "b"
		other.Mapping.TargetPort++
		v := &responsibility{Candidate: other}
		if _, ok := db.shareForWrite(v, mapping.Facts{}); ok != (i != 0) {
			t.Fatal("prepared dynamic key not checked by protocol and family", i)
		}
		other.Owner.GroupID = "another-group"
		if _, ok := db.share(other); !ok {
			t.Fatal("different logical group conflated with held listener")
		}
	}
}

func TestInterfaceStatusDropsUnlistedQueries(t *testing.T) {
	previous := []api.GatewayInterface{{Family: "IPv6", Interface: "wan", State: "Ready", Addresses: []api.GatewayAddress{{Address: "2600::1"}}}}
	if got := interfaceStatus(previous, mapping.Facts{Revision: "2", Interfaces: map[g.Query]g.Snapshot{}}); len(got) != 0 {
		t.Fatal("a complete enumeration must remove interfaces outside current authorization")
	}
	if got := interfaceStatus(previous, mapping.Facts{Reason: "GatewayUnknown"}); len(got) != 1 || !got[0].Stale || got[0].State != "Unknown" || len(got[0].Addresses) != 1 {
		t.Fatal("management outage treated as an empty interface list")
	}
}

func TestInterfaceDiagnosticsCapacity(t *testing.T) {
	gw := dualSlots().Gateway
	q := g.Query{Interface: "wan", Family: "IPv6"}
	snapshot := g.Snapshot{Query: q, State: "Ready"}
	for i := 0; i < 5000; i++ {
		snapshot.Addresses = append(snapshot.Addresses, g.Address{Address: "2600::1", State: "Available", Category: "GlobalUnicast"})
	}
	f := mapping.Facts{Revision: "2", Capabilities: g.Capabilities{Permissions: []string{"Read"}},
		Interfaces: map[g.Query]g.Snapshot{q: snapshot}}
	management(gw, f)
	condition := meta.FindStatusCondition(gw.Status.Conditions, "InterfaceStatusComplete")
	if gw.Status.Interfaces != nil || condition == nil || condition.Reason != "StatusCapacityExceeded" {
		t.Fatal("oversized list silently reported as complete")
	}
	delete(f.Interfaces, q)
	management(gw, f)
	if meta.FindStatusCondition(gw.Status.Conditions, "InterfaceStatusComplete") != nil {
		t.Fatal("capacity warning survived a complete empty enumeration")
	}
}
