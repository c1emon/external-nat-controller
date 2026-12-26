package controller

import (
	"context"
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type noReservation struct{ client.Reader }

func (noReservation) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return apierrors.NewNotFound(api.GroupVersion.WithResource("vipreservations").GroupResource(), "missing")
}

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
	return &cycle{Engine: &Engine{Client: statusSink{}, Store: &Store{Reader: noReservation{}}}, db: db, input: in}, r, v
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
		if !eligible(q, v, in.Facts, plans, true) {
			t.Error("unique free VIP blocked at submission")
		}
		if eligible(q, v, in.Facts, plans, false) {
			t.Fatal("pending policy")
		}
		stale := in.Facts
		stale.Revision = "3"
		if eligible(q, v, stale, plans, true) || eligible(q, v, in.Facts, append(slices.Clone(plans), p), true) {
			t.Fatal("stale or duplicate selection")
		}
		v.Reservation = "Cooperative"
		if eligible(q, v, in.Facts, plans, true) {
			t.Fatal("wrong protection mode")
		}
		v.Reservation = p.Reservation
		v.Base, v.Version = "1", "2"
		in.Old = append(in.Old, v.prior())
		if !eligible(q, v, in.Facts, in.Plans(), true) {
			t.Error("existing alternative lost eligibility")
		}
		in.Old = in.Old[:1]
		slices.Reverse(q.Choices[0].Options)
	}
	in.Old = nil
	p := in.Plans()[1]
	if p.Reason != "AmbiguousVIP" || eligible(q, &responsibility{Candidate: q.Choices[0].Options[0]}, in.Facts, in.Plans(), true) {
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
			if plans[0].Action != mapping.Keep || plans[1].Reason != why || eligible(r, v, in.Facts, plans, true) {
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
			if !eligible(r, v, in.Facts, in.Plans(), true) {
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
	check := func(reason, eligible string) {
		t.Helper()
		r.Resolve()
		c.input.Requests[0] = r
		plans := c.input.Plans()
		if plans[0].Action != mapping.Keep || plans[1].Action != mapping.Wait || plans[2].Action != mapping.Wait {
			t.Fatal("duplicate changed prior responsibility")
		}
		s := c.results(t.Context(), r, plans, c.db, c.input.Facts, true)
		if len(s.Mappings) != 1 || s.Mappings[0].MappingID != v.Mapping.MappingID || s.Mappings[0].Eligible != eligible || len(s.Decisions) != 2 || s.Decisions[0].Reason != reason || s.Decisions[1].Reason != "Duplicate" || s.Decisions[1].Eligible != "False" {
			t.Errorf("mappings=%d decisions=%v", len(s.Mappings), s.Decisions)
		}
	}
	check("Existing", "True")
	slices.Reverse(r.App.Spec.Mappings)
	check("Existing", "True")
	msg := "broken"
	r.Service.Status.LoadBalancer.Ingress[0].Ports = []core.PortStatus{{Port: 443, Protocol: "TCP", Error: &msg}}
	check("PortError", "Unknown")
	r.Service.Status.LoadBalancer.Ingress[0].Ports = nil
	c.input.Facts = mapping.Facts{Reason: "GatewayUnknown"}
	check("GatewayUnknown", "Unknown")
}
