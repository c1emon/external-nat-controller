package controller

import (
	"context"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type statusSink struct {
	client.Client
	err error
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
