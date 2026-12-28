package controller

import (
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func firewallCandidate(t *testing.T, mode string) mapping.Candidate {
	t.Helper()
	_, _, prior := existingMapping()
	c := prior.Candidate
	m := &c.Mapping
	m.Family, m.TargetAddress, m.Mode = "IPv6", "2606:4700:ffff::40", mode
	m.ExternalAddress, m.ExternalPort = "fd40::2", 8443
	if mode == "Firewall" {
		c.Group, c.Owner.GroupID = "", ""
		m.AddressType, m.ExternalAddress, m.ExternalPort = "Direct", m.TargetAddress, m.TargetPort
	}
	var err error
	c.Mapping, err = mapping.Identify(c.Owner, *m)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func firewallCycle(t *testing.T) (*cycle, mapping.Request, *record) {
	t.Helper()
	c, q, _ := existingMapping()
	r := newRecord("default", q.App, q.Gateway)
	r.UID, r.secret.UID, r.secret.ResourceVersion = "journal", "journal", "1"
	q.App.Generation, q.App.Finalizers, q.App.Status.StartBinding = 1, []string{finalizer}, r.binding()
	snapshot := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: SnapshotName, Namespace: "default", UID: "snap"},
		Data: map[string]string{"source": "committed", "policy.yaml": independentPolicy, claimRequesterKey: noClaims}}
	cl := fake.NewClientBuilder().WithObjects(snapshot, r.secret).Build()
	c.Reader, c.Writer = cl, cl
	c.db = inventory{r.AppUID: r}
	c.batch.Name, c.batch.Gateway = r.Gateway, q.Gateway
	return c, q, r
}

func TestFirewallJournalPromotion(t *testing.T) {
	c, q, r := firewallCycle(t)
	add := func(candidate mapping.Candidate) error {
		return c.prepareReservation(t.Context(), c.db, q.App,
			mapping.Plan{Candidate: candidate, PolicyVersion: "1"}, func() bool { return true })
	}
	if err := add(q.Choices[0].Options[0]); err != nil || len(r.Entries) != 1 || r.Format != 1 {
		t.Fatal("static admission changed the format", err)
	}
	direct := firewallCandidate(t, "Firewall")
	bad := direct
	bad.Group = "public"
	if err := add(bad); err == nil || r.Format != 1 || len(r.Entries) != 1 {
		t.Fatal("invalid candidate promoted the journal")
	}
	if err := add(direct); err != nil {
		t.Fatal(err)
	}
	got, err := decode(r.secret)
	id := direct.Mapping.MappingID
	if err != nil || got.Format != 2 || len(got.Entries) != 2 || got.Entries[id].Candidate != direct {
		t.Fatal("mixed journal not recovered", err)
	}
	for _, corrupt := range []func(*mapping.Candidate){
		func(v *mapping.Candidate) { v.Group = "six" },
		func(v *mapping.Candidate) { v.Owner.GroupID = "group" },
		func(v *mapping.Candidate) { v.Mapping.ExternalAddress = "2606:4700:FFFF::40" },
		func(v *mapping.Candidate) { v.Mapping.TargetPort++ },
		func(v *mapping.Candidate) { v.Mapping.ExternalAddress, v.Mapping.TargetAddress = "fd40::2", "fd40::2" },
		func(v *mapping.Candidate) { v.Mapping.MappingID = "other" },
	} {
		got.Entries[id].Candidate = direct
		corrupt(&got.Entries[id].Candidate)
		if got.valid() {
			t.Fatal("invalid Direct identity recovered")
		}
	}
}

func TestFirewallModeSwitchFence(t *testing.T) {
	t.Run("mode-change", func(t *testing.T) { checkSwitchFence(t, "Firewall") })
	t.Run("no-match", func(t *testing.T) { checkSwitchFence(t, "") })
}

func checkSwitchFence(t *testing.T, firstMode string) {
	c, q, r := firewallCycle(t)
	dnat, direct := firewallCandidate(t, "DNAT"), firewallCandidate(t, "Firewall")
	dnat.Reservation, direct.Reservation = "Cooperative", "Cooperative"
	v := &responsibility{Candidate: dnat, Service: target(q.App), Policy: "p", Generation: 1}
	r.Entries[v.Mapping.MappingID] = v
	direct.Owner.MappingUID = "other"
	direct.Owner.GatewayUID = "other-gateway"
	if _, ok := c.db.share(direct); ok {
		t.Fatal("unbound reservation was shared across gateways")
	}
	v.initializeReservation(policySA, nil)
	v.ReservationUID, v.RequestGeneration, v.ReservationGeneration = "original", 1, 1
	direct.Owner.GatewayUID = v.Owner.GatewayUID
	if _, ok := c.db.share(direct); ok {
		t.Fatal("different applicant shared the same target across modes")
	}
	direct.Owner.GatewayUID = "other-gateway"
	if _, ok := c.db.share(direct); !ok {
		t.Fatal("same Service on an independent gateway was blocked")
	}
	direct.Owner.GatewayUID = v.Owner.GatewayUID
	v.register(&operation{ID: "create", Kind: "Create", Expected: "5", Term: "old", Round: "1", Pending: true})
	q.Gateway.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{CIDRs: []api.Name{"2606:4700:ffff::/64"}, Mode: "Firewall"}}}
	v.invalidateReservation()
	for _, mode := range []string{firstMode, "DNAT", "Firewall", "DNAT"} {
		q.Gateway.Spec.IPv6.Rules[0].Mode = mode
		if mode == "" {
			// A missing rule is a withdrawal even if the original mode
			// returns while the Claim is invalidated.
			q.Gateway.Spec.IPv6.Rules[0].CIDRs = []api.Name{"2600::/64"}
			q.Gateway.Spec.IPv6.Rules[0].Mode = "DNAT"
		} else {
			q.Gateway.Spec.IPv6.Rules[0].CIDRs = []api.Name{"2606:4700:ffff::/64"}
		}
		if err := c.local(t.Context()); err != nil {
			t.Fatal(err)
		}
		var err error
		r, err = decode(r.secret)
		if err != nil {
			t.Fatal(err)
		}
		c.db[r.AppUID] = r
		v = r.Entries[dnat.Mapping.MappingID]
		if r.Format != 2 || !v.Invalidated || !v.Cleaning || !v.ModeChanged || v.Withdrawn || !v.needsFence() {
			t.Fatal("switch retracted cleanup or lost the late write")
		}
		old := r.journal
		old.Format = 1
		if old.valid() {
			t.Fatal("legacy format accepted a switch marker")
		}
	}
	v.register(&operation{ID: "delete", Kind: "Delete", Expected: "6", Term: "new", Round: "2", Pending: true})
	rev, off := "7", false
	o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev},
		Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off},
		Coverage:   gateway.Coverage{Declarations: true, Risks: true}}
	v.withdraw(o, true)
	if v.Withdrawn {
		t.Fatal("incomplete runtime released protection")
	}
	o.Coverage.Runtime = true
	v.withdraw(o, false)
	if v.Withdrawn {
		t.Fatal("late writer not excluded")
	}
	o.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "Unknown"}}
	v.withdraw(o, true)
	if v.Withdrawn {
		t.Fatal("risk released protection")
	}
	o.Risks = nil
	v.withdraw(o, true)
	if !v.Withdrawn || v.Op.Pending || v.CreateOp.Pending {
		t.Fatal("verified deletion did not finish cleanup")
	}
	if _, ok := c.db.share(direct); ok {
		t.Fatal("new mode bypassed Claim release")
	}
}

func TestFirewallEndpointMismatch(t *testing.T) {
	for _, field := range []string{"address", "category"} {
		t.Run(field, func(t *testing.T) {
			v := responsibility{Candidate: firewallCandidate(t, "Firewall"), Base: "1", Op: &operation{Kind: "Create", Pending: true}}
			now := time.Unix(100, 0)
			rev, off := "4", false
			ep := gateway.Endpoint{Address: v.Mapping.TargetAddress, Category: "GlobalUnicast", EndpointVersion: "3",
				Commit: gateway.Commit{Result: "Succeeded", AppliedAt: &now}, Runtime: gateway.Runtime{Result: "Match", CheckedAt: &now}}
			o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev},
				Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
				Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off},
				Mappings:   []gateway.Declaration{{Mapping: v.Mapping, BaseRevision: "1", MappingVersion: "2", Phase: "Active", Endpoints: []gateway.Endpoint{ep}}}}
			v.inspect(o, true)
			late := now.Add(time.Minute)
			ep.Runtime.CheckedAt = &late
			if field == "address" {
				ep.Address = "2606:4700:ffff::41"
			} else {
				ep.Category = "ULA"
			}
			o.Mappings[0].Endpoints[0] = ep
			lost := responsibility{Candidate: v.Candidate, Base: "1", Op: &operation{Kind: "Create", Pending: true}}
			lost.inspect(o, true)
			if !lost.Cleaning || lost.Version != "2" || lost.needsFence() || len(lost.History) != 0 ||
				mapping.Inspect(lost.intent(), o, nil).Accepted != mapping.Yes {
				t.Fatal("lost receipt could not be correlated for deletion")
			}
			result := v.inspect(o, true)
			if !v.Cleaning || !v.risky() || !result.EndpointMismatch || !result.Uncertain || result.Accepted != mapping.Yes ||
				len(result.Entries) != 0 || len(v.History) != 1 || !v.History[0].CheckedAt.Equal(now) {
				t.Fatal("unexpected endpoint changed verified evidence or lost cleanup authority")
			}
			if !affectsEndpoint(&v, "unknown-target") {
				t.Fatal("unexpected forwarding target was assumed safe")
			}
			o.Mappings[0].Mapping.ExternalAddress, o.Mappings[0].Mapping.TargetAddress = "2606:4700:ffff::42", "2606:4700:ffff::42"
			if mapping.Inspect(v.intent(), o, nil).Accepted != mapping.Unknown {
				t.Fatal("mismatched network identity authorized deletion")
			}
			o.Mappings[0].Mapping = v.Mapping
			o.Mappings[0].BaseRevision = "0"
			if mapping.Inspect(v.intent(), o, nil).Accepted != mapping.Unknown {
				t.Fatal("mismatched declaration authorized deletion")
			}
		})
	}
}

func TestFirewallLateRenewalAndViolation(t *testing.T) {
	v := responsibility{Candidate: firewallCandidate(t, "Firewall"), Intent: "Reserve",
		RequestID: "first", RequestGeneration: 1, ReservationUID: "claim", ReservationGeneration: 1,
		Invalidated: true, Withdrawn: true, Cleaning: true, ModeChanged: true, RenewID: "late"}
	v.Reservation = "Cooperative"
	x := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), UID: "claim",
		Generation: 2, Finalizers: []string{finalizer}}, Spec: v.claimSpec()}
	x.Spec.RequestID = "late"
	if v.readyForRenewal() || !v.observeClaimIdentity(x, "edge") || v.RequestID != "late" || !v.Cleaning || !v.ModeChanged {
		t.Fatal("late Reserve was reused or lost instead of retained for Release")
	}
	v.withdraw(gateway.Observation{}, false)
	if !v.Withdrawn {
		t.Fatal("late Reserve stranded the cleanup")
	}
	port := uint16(8443)
	for _, d := range []gateway.Deviation{{TargetPort: &port}, {ExternalPort: &port}} {
		var status api.NATGatewayStatus
		captureViolations(&status, mapping.Facts{Observation: gateway.Observation{Mappings: []gateway.Declaration{{
			Mapping: v.Mapping, MappingVersion: "2", Deviations: []gateway.Deviation{d},
		}}}})
		if !status.Paused || len(status.Incidents) != 1 {
			t.Fatal("direct port deviation did not pause the gateway")
		}
	}
}
