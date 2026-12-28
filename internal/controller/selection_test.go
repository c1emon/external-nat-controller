package controller

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func existingMapping() (*cycle, mapping.Request, *responsibility) {
	all := []intstr.IntOrString{intstr.FromString("*")}
	g := &api.NATGateway{
		ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "g"},
		Spec: api.NATGatewaySpec{
			Interface: "wan",
			Policies: []api.Policy{{
				AllowedNamespaces: []api.Name{"default"}, AllowedProtocols: []string{"TCP"}, AllowedModes: []string{"DNAT"},
				AllowedVIPCIDRs: []api.Name{"*"}, AllowedExternalIPGroups: []string{"*"}, AllowedServicePorts: all, AllowedExternalPorts: all,
			}},
			ExternalIPGroups: []api.ExternalIPGroup{{Name: "public", Family: "IPv4", Addresses: []api.Name{"203.0.113.10"}}},
		},
		Status: api.NATGatewayStatus{ConfirmedBy: "yes", GatewayUID: "g", ExternalIPGroups: []api.GroupIdentity{{Name: "public", GroupID: "1"}}},
	}
	svc := &core.Service{
		ObjectMeta: meta.ObjectMeta{UID: "s", Namespace: "default", Name: "svc"},
		Spec:       core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443, Protocol: "TCP"}}},
		Status:     core.ServiceStatus{LoadBalancer: core.LoadBalancerStatus{Ingress: []core.LoadBalancerIngress{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}}},
	}
	policy := mapping.ParsePolicy("defaultFamilies: [IPv4]\nvipReservation: {default: Independent}")
	ext := intstr.FromInt(9443)
	app := &api.NATMapping{
		ObjectMeta: meta.ObjectMeta{UID: "a", Name: "a", Namespace: "default"},
		Spec: api.NATMappingSpec{
			Gateway: "edge", ServiceRef: api.ServiceReference{Name: "svc"},
			Mappings: []api.MappingGroup{{IPs: []api.Name{"192.0.2.1"}, ExternalPorts: &ext}},
		},
	}
	r := mapping.Request{Policy: policy, App: app, Gateway: g, Service: svc}
	r.Resolve()
	old := r.Choices[0].Options[0]
	v := &responsibility{Candidate: old, Base: "1", Version: "2"}
	db := inventory{"a": {journal: journal{AppUID: "a", Gateway: "edge", Entries: map[string]*responsibility{old.Mapping.MappingID: v}}}}
	in := mapping.Input{Gateway: g, Current: true, Facts: mapping.Facts{Revision: "2", Decisions: map[string]string{old.Mapping.MappingID: "Allow"}}}

	r.App.Status = api.NATMappingStatus{StartedUID: "a", StartBinding: "binding", Eligible: "True", Mappings: []api.MappingResult{{MappingID: old.Mapping.MappingID, Eligible: "True"}}}
	in.Old = db.Prior(g.Name)
	in.Requests = []mapping.Request{r}
	snapshot := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: SnapshotName, Namespace: "default", UID: "snap"}, Data: map[string]string{"source": "committed", "policy.yaml": independentPolicy, claimRequesterKey: noClaims}}
	reader := fake.NewClientBuilder().WithObjects(snapshot).Build()
	return &cycle{Engine: &Engine{Client: statusSink{}, Store: &Store{Namespace: "default", Reader: reader}}, db: db, input: in}, r, v
}

func TestEligibleAfterArbitration(t *testing.T) {
	c, r, _ := existingMapping()
	q := r
	q.App = r.App.DeepCopy()
	q.App.UID = "b"
	q.App.Name = "b"
	port := intstr.FromInt(8443)
	q.App.Spec.Mappings = []api.MappingGroup{{ExternalPorts: &port}}
	q.Resolve()
	in := c.input
	in.Requests = append(in.Requests, q)
	for _, o := range q.Choices[0].Options {
		in.Facts.Decisions[o.Mapping.MappingID] = "Allow"
	}
	for range 2 {
		plans := in.Plans()
		p := plans[len(plans)-1]
		if p.Action != mapping.Add || p.Mapping.TargetAddress != "192.0.2.2" {
			t.Fatal("missing alternative")
		}
		v := &responsibility{Candidate: p.Candidate}
		if !eligible(mapping.IndexRequest(q, plans), v, in.Facts, true) {
			t.Error("unique free VIP blocked at submission")
		}
		if eligible(mapping.IndexRequest(q, plans), v, in.Facts, false) {
			t.Fatal("pending policy")
		}
		stale := in.Facts
		stale.Revision = "3"
		if eligible(mapping.IndexRequest(q, plans), v, stale, true) || eligible(mapping.IndexRequest(q, append(slices.Clone(plans), p)), v, in.Facts, true) {
			t.Fatal("stale or duplicate selection")
		}
		v.Reservation = "Cooperative"
		if eligible(mapping.IndexRequest(q, plans), v, in.Facts, true) {
			t.Fatal("wrong protection mode")
		}
		v.Reservation = p.Reservation
		v.Base, v.Version = "1", "2"
		in.Old = append(in.Old, v.prior())
		if !eligible(mapping.IndexRequest(q, in.Plans()), v, in.Facts, true) {
			t.Error("existing alternative lost eligibility")
		}
		in.Old = in.Old[:1]
		slices.Reverse(q.Choices[0].Options)
	}
	in.Old = nil
	p := in.Plans()[1]
	if p.Reason != "AmbiguousVIP" || eligible(mapping.IndexRequest(q, in.Plans()), &responsibility{Candidate: q.Choices[0].Options[0]}, in.Facts, true) {
		t.Fatal("unresolved ambiguity allowed")
	}
}

func TestExistingSelectionFailure(t *testing.T) {
	for _, why := range []string{"PortError", "ReservationUnknown"} {
		t.Run(why, func(t *testing.T) {
			c, r, v := existingMapping()
			msg := "unavailable"
			if why == "PortError" {
				r.Service.Status.LoadBalancer.Ingress[0].Ports = []core.PortStatus{{Port: 443, Protocol: "TCP", Error: &msg}}
			} else {
				r.Policy.VIP.Default = ""
			}
			r.Resolve()
			in := c.input
			in.Requests[0] = r
			plans := in.Plans()
			if plans[0].Action != mapping.Keep || plans[1].Reason != why || eligible(mapping.IndexRequest(r, plans), v, in.Facts, true) {
				t.Errorf("prior=%s decision=%s", plans[0].Action, plans[1].Reason)
			}
			s := c.results(t.Context(), r, plans, c.db, in.Facts, true)
			if s.Eligible != "Unknown" || len(s.Decisions) != 1 || s.Decisions[0].Reason != why || len(s.Mappings) != 1 || s.Mappings[0].Reason != why {
				t.Errorf("lost diagnosis: %v", s.Decisions)
			}
			r.Service.Status.LoadBalancer.Ingress[0].Ports = nil
			r.Policy.VIP.Default = "Independent"
			r.Resolve()
			in.Requests[0] = r
			if !eligible(mapping.IndexRequest(r, in.Plans()), v, in.Facts, true) {
				t.Fatal("recovered selection blocked")
			}
		})
	}
}

func TestExistingDuplicate(t *testing.T) {
	c, r, v := existingMapping()
	copyGroup := r.App.Spec.Mappings[0]
	copyGroup.Name = "copy"
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, copyGroup)
	check := func(index int, reason, eligible string) {
		t.Helper()
		r.Resolve()
		c.input.Requests[0] = r
		c.input.Old = c.db.Prior("edge")
		plans := c.input.Plans()
		if plans[0].Action != mapping.Keep || slices.ContainsFunc(plans[1:], func(p mapping.Plan) bool { return p.Action != mapping.Wait }) {
			t.Fatal("duplicate changed prior responsibility")
		}
		s := c.results(t.Context(), r, plans, c.db, c.input.Facts, true)
		if len(s.Mappings) != 1 || s.Mappings[0].Index != int32(index) || s.Mappings[0].MappingID != v.Mapping.MappingID ||
			s.Mappings[0].Eligible != eligible || len(s.Decisions) != len(r.App.Spec.Mappings) || s.Decisions[index].Reason != reason {
			t.Errorf("mappings=%d decisions=%v", len(s.Mappings), s.Decisions)
		}
		for i, d := range s.Decisions {
			if int(d.Index) != i || i != index && (d.Reason != "Duplicate" || d.Eligible != "False" || d.MappingID != "" || d.ClaimName != "") {
				t.Fatalf("wrong duplicate owner at %d", i)
			}
		}
		if ch, ok := r.AuthorizedChoice(v.Candidate); !ok || ch.Index != index {
			t.Fatal("budget fallback chose a different declaration")
		}
	}
	check(0, "Existing", "True")
	slices.Reverse(r.App.Spec.Mappings)
	check(1, "Existing", "True")
	msg := "broken"
	r.Service.Status.LoadBalancer.Ingress[0].Ports = []core.PortStatus{{Port: 443, Protocol: "TCP", Error: &msg}}
	check(1, "PortError", "Unknown")
	r.Service.Status.LoadBalancer.Ingress[0].Ports = nil
	facts := c.input.Facts
	c.input.Facts = mapping.Facts{Reason: "GatewayUnknown"}
	check(1, "GatewayUnknown", "Unknown")
	c.input.Facts = facts

	// Same name and resulting endpoint, but different written selectors.
	r.App.Spec.Mappings[0].Name = ""
	r.App.Spec.Mappings[0].Protocols = []api.Protocol{"TCP"}
	check(1, "Existing", "True")
	r.App.Spec.Mappings[0] = r.App.Spec.Mappings[1]
	check(0, "Existing", "True") // indistinguishable copies
	r.App.Spec.Mappings = []api.MappingGroup{copyGroup}
	check(0, "Existing", "True") // sole remaining copy

	// Without a source hint, distinct declarations still have a stable
	// display owner across permutations, independent of their list index.
	v.Source = ""
	another := copyGroup
	another.Name = "another"
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, another)
	check(1, "Existing", "True")
	slices.Reverse(r.App.Spec.Mappings)
	check(0, "Existing", "True")
}

func TestRememberDeclarationSource(t *testing.T) {
	c, r, v := existingMapping()
	rec := newRecord("system", r.App, r.Gateway)
	rec.UID, rec.secret.UID, rec.secret.ResourceVersion = "record", "record", "1"
	v.Service, v.Policy, v.Generation = target(r.App), "p", 1
	id := v.Mapping.MappingID
	rec.Entries[id] = v
	reload := func() {
		t.Helper()
		var err error
		rec.secret.Data, err = encode(rec.journal)
		if err != nil || (v.Source != "") != bytes.Contains(rec.secret.Data["journal"], []byte(`"Source"`)) {
			t.Fatal("unexpected journal encoding", err)
		}
		rec, err = decode(rec.secret)
		if err != nil || rec.Entries[id].Source != v.Source {
			t.Fatal("declaration source did not survive recovery", err)
		}
		v = rec.Entries[id]
	}
	v.Source = "" // pre-upgrade journal
	reload()
	r.App.Spec.Mappings[0].Name = "original"
	r.Resolve()
	rec.secret.Annotations["padding"] = strings.Repeat("p", 1500<<10)
	rec.rememberSources(r)
	if v.Source != "" {
		t.Fatal("display metadata consumed cleanup capacity")
	}
	delete(rec.secret.Annotations, "padding")
	rec.rememberSources(r)
	if v.Source == "" || v.Source != r.Choices[0].Options[0].Source {
		t.Fatal("missing legacy backfill")
	}
	reload()
	copyGroup := r.App.Spec.Mappings[0]
	copyGroup.Name = "copy"
	r.App.Spec.Mappings = append([]api.MappingGroup{copyGroup}, r.App.Spec.Mappings...)
	r.Resolve()
	rec.rememberSources(r)
	c.input.Requests[0], c.input.Old = r, []mapping.Prior{v.prior()}
	if p := c.input.Plans(); p[1].Reason != "Duplicate" || p[2].Reason != "Existing" || p[2].Mapping.MappingID != id {
		t.Fatal("prepended named duplicate took over a recovered declaration")
	}
	r.App.Spec.Mappings = r.App.Spec.Mappings[:1]
	r.Resolve()
	rec.rememberSources(r)
	if v.Source != r.Choices[0].Options[0].Source || v.Mapping.MappingID != id || v.Version != "2" {
		t.Fatal("sole surviving declaration lost the existing mapping")
	}
	reload()
}
