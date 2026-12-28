package controller

import (
	"context"
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type statusSink struct {
	client.Client
	err error
}

// Single-request fixtures start their own read-only publication.
func (e *Engine) results(ctx context.Context, r mapping.Request, plans []mapping.Plan, db inventory, f mapping.Facts, current bool) api.NATMappingStatus {
	var reads statusReads
	if e.Store != nil {
		reads.snap = e.Read(ctx)
	}
	return projectStatus(mapping.IndexRequest(r, plans), db, f, current, reads.collect(ctx, e, r, plans, db))
}

type statusUpdate struct {
	client.SubResourceWriter
	err error
}

func (c statusSink) Status() client.SubResourceWriter { return statusUpdate{err: c.err} }
func (u statusUpdate) Update(context.Context, client.Object, ...client.SubResourceUpdateOption) error {
	return u.err
}

func TestLocalInvalidation(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"ReferenceDenied", "False"}, {"WaitingService", "False"}, {"WaitingGateway", "Unknown"}, {"NotLoadBalancer", "False"},
		{"ServiceUnknown", "Unknown"}, {"PolicyUnknown", "Unknown"}, {"DependencyUnknown", "Unknown"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			a := &api.NATMapping{}
			a.UID = "app"
			a.Generation = 2
			a.Status = api.NATMappingStatus{StartedUID: "app", StartBinding: "binding", Eligible: "True",
				Mappings: []api.MappingResult{{MappingID: "id"}}, Decisions: []api.Decision{{Index: 0}}}
			r := mapping.Request{App: a, Reason: tc.reason}
			old := &responsibility{Cleaning: tc.reason == "WaitingService"}
			db := inventory{"app": {journal: journal{Entries: map[string]*responsibility{"id": old}}}}
			c := cycle{Engine: &Engine{Client: statusSink{}}, db: db, input: mapping.Input{Requests: []mapping.Request{r}}}
			c.invalidate(t.Context())
			s := a.Status
			if s.Eligible != tc.want || s.Reason != tc.reason || s.ObservedGeneration != 2 || len(s.Mappings)+len(s.Decisions) != 0 {
				t.Fatalf("unexpected invalidation for %s: eligible=%s", tc.reason, s.Eligible)
			}
			final := c.results(t.Context(), r, nil, db, mapping.Facts{}, true)
			if final.Reason != s.Reason || final.Eligible != s.Eligible || len(final.Decisions)+len(final.Mappings) != 0 {
				t.Errorf("publication disagrees with local invalidation: %s -> %s", s.Eligible, final.Eligible)
			}
			if s.StartedUID != "app" || s.StartBinding != "binding" {
				t.Fatal("lost lifecycle markers")
			}
		})
	}
}

func TestUnresolvedApplication(t *testing.T) {
	e := new(Engine)
	for _, tc := range []struct{ reason, want string }{
		{"WaitingService", "Unknown"}, {"WaitingGateway", "Unknown"}, {"ReferenceDenied", "False"},
		{"ServiceUnknown", "Unknown"}, {"NotLoadBalancer", "False"},
	} {
		r := mapping.Request{App: &api.NATMapping{}, Reason: tc.reason}
		s := e.results(t.Context(), r, nil, nil, mapping.Facts{}, true)
		if s.Eligible != tc.want || s.Reason != tc.reason || len(s.Decisions)+len(s.Mappings) != 0 {
			t.Errorf("%s: eligible=%s", tc.reason, s.Eligible)
		}
	}
}

func TestPublishStatusMarkers(t *testing.T) {
	a := &api.NATMapping{}
	a.Status = api.NATMappingStatus{StartedUID: "app", StartBinding: "binding", CompletedUID: "app", CompletedDeletion: "when", Eligible: "True"}
	s := unavailableStatus(a, "ReferenceDenied", nil)
	e := &Engine{Client: statusSink{err: errSync}}
	if e.publishStatus(t.Context(), a, s) != errSync || a.Status.Eligible != "True" {
		t.Fatal("failed write changed local status")
	}
	e.Client = statusSink{}
	if err := e.publishStatus(t.Context(), a, s); err != nil {
		t.Fatal(err)
	}
	if a.Status.Eligible != "False" || a.Status.StartedUID != "app" || a.Status.StartBinding != "binding" || a.Status.CompletedUID != "app" || a.Status.CompletedDeletion != "when" {
		t.Fatal("lost lifecycle markers")
	}
}

func TestDeletingApplication(t *testing.T) {
	now := meta.Now()
	a := &api.NATMapping{}
	a.DeletionTimestamp = &now
	a.Status.Decisions = []api.Decision{{Eligible: "True"}}
	r := mapping.Request{App: a}
	c := cycle{Engine: &Engine{Client: statusSink{}}, input: mapping.Input{Requests: []mapping.Request{r}}}
	c.invalidate(t.Context())
	for _, s := range []api.NATMappingStatus{a.Status, c.results(t.Context(), r, nil, nil, mapping.Facts{}, true)} {
		if s.Eligible != "False" || s.Reason != "Withdrawn" || len(s.Decisions)+len(s.Mappings) != 0 {
			t.Fatal("deleting application must remain ineligible")
		}
	}
}

func TestCleanupPublication(t *testing.T) {
	for _, tc := range []string{"deleting", "removed", "family", "denied", "policy unknown"} {
		t.Run(tc, func(t *testing.T) {
			c, r, v := existingMapping()
			denied := tc == "denied" || tc == "policy unknown"
			switch tc {
			case "deleting", "denied", "policy unknown":
				now := meta.Now()
				r.App.DeletionTimestamp = &now
				if denied {
					r.Reason = "ReferenceDenied"
					if tc == "policy unknown" {
						r.Reason = "PolicyUnknown"
					}
				}
			case "family":
				r.App.Spec.Mappings[0].IPs = nil
				r.Service.Status.LoadBalancer.Ingress = nil
			case "removed":
				r.Service.Status.LoadBalancer.Ingress = r.Service.Status.LoadBalancer.Ingress[1:]
			}
			r.Resolve()
			v.Cleaning = c.input.Invalid(r, v.prior())
			if !v.Cleaning {
				t.Fatal("expected local cleanup")
			}
			c.input.Requests[0] = r
			c.input.Old = c.db.Prior("edge")
			c.input.Facts = mapping.Facts{Reason: "GatewayUnknown"}
			c.invalidate(t.Context())
			check := func(s api.NATMappingStatus) {
				t.Helper()
				if len(s.Mappings) != 0 || s.Eligible != "False" {
					t.Errorf("eligible=%s reason=%s mappings=%d", s.Eligible, s.Reason, len(s.Mappings))
				}
				if denied {
					if len(s.Decisions) != 0 || s.Reason != r.Reason {
						t.Error("restricted cleanup disclosed")
					}
				} else {
					want := api.Decision{Index: 0, Reason: "Cleaning", Eligible: "False"}
					if tc == "deleting" || tc == "removed" {
						want.Family = "IPv4" // explicit IP
					}
					if tc == "deleting" {
						want.Protocol = "TCP"
					}
					if !slices.Equal(s.Decisions, []api.Decision{want}) {
						t.Errorf("missing cleanup: %v", s.Decisions)
					}
				}
			}
			check(r.App.Status)
			if r.App.Status.StartedUID != "a" || r.App.Status.StartBinding != "binding" {
				t.Fatal("lost binding")
			}
			r.App.Status = api.NATMappingStatus{}
			status := func() api.NATMappingStatus {
				return c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
			}
			check(status())
			v.Withdrawn = true
			c.input.Old = c.db.Prior("edge")
			check(status())
			delete(c.db["a"].Entries, v.Mapping.MappingID)
			if r.App.DeletionTimestamp == nil {
				if s := status(); s.Eligible != "Unknown" || len(s.Decisions) != 1 || s.Decisions[0].Reason != "WaitingVIP" {
					t.Fatal("stale cleanup")
				}
			}
		})
	}
}

func TestMissingVIPCleanupScope(t *testing.T) {
	c, r, v := existingMapping()
	v.Cleaning = true
	r.Service.Status.LoadBalancer.Ingress = nil
	r.App.Spec.Mappings[0].IPs = []api.Name{"192.0.2.2", "192.0.2.1"}
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{IPs: []api.Name{"192.0.2.1"}})
	check := func(want string) {
		t.Helper()
		r.Resolve()
		c.input.Requests[0] = r
		s := c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
		if len(s.Decisions) != 3 || s.Decisions[0].Reason != "WaitingVIP" || s.Decisions[1].Reason != want || s.Decisions[2].Reason != "WaitingVIP" || len(s.Mappings) != 0 {
			t.Errorf("cleanup scope: %v", s.Decisions)
		}
	}
	check("Cleaning")
	r.Service.UID = "new"
	check("WaitingVIP")
	r.Service.UID = "s"
	r.Gateway.Spec.Policies = nil
	check("WaitingVIP")
}

func TestMissingVIPCleanupFollowsPlan(t *testing.T) {
	c, r, v := existingMapping()
	v.Cleaning = true
	r.Service.Status.LoadBalancer.Ingress = nil
	r.App.Spec.Mappings[0].IPs = []api.Name{"192.0.2.2", "192.0.2.1"}
	r.Resolve()
	c.input.Requests[0] = r
	plans := c.input.Plans()
	slices.Reverse(plans)
	// The two VIPs share a group, protocol and family. Even with the first
	// choice filtered out, only the second has a matching responsibility.
	for _, reordered := range [][]mapping.Plan{plans, plans[:1]} {
		status := projectStatus(mapping.IndexRequest(r, reordered), c.db, c.input.Facts, true, nil)
		if len(status.Decisions) != min(2, len(reordered)) || status.Decisions[0].Reason != "Cleaning" ||
			len(status.Decisions) > 1 && status.Decisions[1].Reason != "WaitingVIP" || len(status.Mappings) != 0 {
			t.Fatalf("cleanup followed output position: %v", status.Decisions)
		}
	}
}

func TestCleaningDoesNotReplaceIndependentResult(t *testing.T) {
	c, r, v := existingMapping()
	port := intstr.FromInt(8443)
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, api.MappingGroup{IPs: []api.Name{"192.0.2.2"}, ExternalPorts: &port})
	r.Service.Status.LoadBalancer.Ingress = r.Service.Status.LoadBalancer.Ingress[1:]
	r.Resolve()
	v.Cleaning = c.input.Invalid(r, v.prior())
	other := r.Choices[1].Options[0]
	id := other.Mapping.MappingID
	active := &responsibility{Candidate: other, Base: "1", Version: "2"}
	c.db["a"].Entries[id] = active
	c.input.Facts.Decisions[id] = "Allow"
	status := func() api.NATMappingStatus {
		c.input.Requests[0] = r
		c.input.Old = c.db.Prior("edge")
		return c.results(t.Context(), r, c.input.Plans(), c.db, c.input.Facts, true)
	}
	s := status()
	if len(s.Decisions) != 2 || s.Decisions[0].Reason != "Cleaning" || s.Decisions[1].Eligible != "True" || len(s.Mappings) != 1 || s.Mappings[0].MappingID != id {
		t.Fatalf("lost independent result: %v", s.Decisions)
	}

	now := meta.Now()
	r.App.DeletionTimestamp = &now
	active.Cleaning = true
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"192.0.2.2/32"}
	r.Resolve()
	s = status()
	if len(s.Mappings) > 0 || !slices.Equal(s.Decisions, []api.Decision{{Index: 1, Family: "IPv4", Protocol: "TCP", Reason: "Cleaning", Eligible: "False"}}) {
		t.Fatalf("unexpected disclosure during deletion: %v", s.Decisions)
	}
}
