package controller

import (
	"context"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type statusSink struct{ client.Client }
type statusUpdate struct{ client.SubResourceWriter }

func (statusSink) Status() client.SubResourceWriter { return statusUpdate{} }
func (statusUpdate) Update(context.Context, client.Object, ...client.SubResourceUpdateOption) error {
	return nil
}

func TestLocalInvalidation(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"ReferenceDenied", "False"}, {"WaitingService", "False"}, {"NotLoadBalancer", "False"},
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
