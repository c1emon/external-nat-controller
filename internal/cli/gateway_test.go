package cli

import (
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func actionGatewayFixture() *api.NATGateway {
	return &api.NATGateway{
		ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "gateway-1", Generation: 3},
		Spec:       api.NATGatewaySpec{Host: "Edge.example", CredentialsRef: "private-ref", ExternalIPGroups: []api.ExternalIPGroup{{Name: "blue"}}},
		Status: api.NATGatewayStatus{ObservedGeneration: 3, GatewayUID: "gateway-1", Connection: "private-connection", ConfirmationID: "permit",
			ExternalIPGroups: []api.GroupIdentity{{Name: "blue", GroupID: "blue-1"}},
			Frozen:           []string{"Firewall"}, FreezeControls: []api.FreezeControl{
				{Scope: "*", Action: "Freeze", ConfirmationID: "whole"},
				{Scope: "Firewall", Action: "Unfreeze", ConfirmationID: "fw"},
				{Scope: "blue", GroupID: "blue-1", Action: "Freeze", ConfirmationID: "local"}},
			Paused: true, Incidents: []api.PauseIncident{{ID: "incident", Reason: "PortViolation", Evidence: []string{"private-evidence"}}}},
	}
}

func checkGatewayAction(t *testing.T, o options, want string, objects ...client.Object) (api.NATGatewayActionSpec, string) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	o.name = "edge"
	spec, prompt, err := gatewayAction(t.Context(), c, o)
	if want == "" {
		if err == nil {
			t.Fatalf("accepted invalid %s", o.verb)
		}
	} else if err != nil || spec.Action != want || spec.Gateway != "edge" || strings.Contains(prompt, "private-") || !strings.Contains(prompt, "gateway-1") {
		t.Fatalf("%s invalid target or disclosure, error %v", o.verb, err)
	}
	return spec, prompt
}

func TestGatewayConfirmationScopes(t *testing.T) {
	g := actionGatewayFixture()
	checkGatewayAction(t, options{verb: "confirm-capabilities", yes: true, confirmationID: "permit"}, "ConfirmCapabilities", g)
	s, _ := checkGatewayAction(t, options{verb: "freeze", group: "blue"}, "Freeze", g)
	if s.Group == nil || *s.Group != "blue" || s.ConfirmationID != "local" || s.Firewall != nil {
		t.Fatal("wrong group")
	}
	s, _ = checkGatewayAction(t, options{verb: "unfreeze", firewall: true, yes: true, confirmationID: "fw"}, "Unfreeze", g)
	if s.Firewall == nil || !*s.Firewall || s.Group != nil {
		t.Fatal("wrong firewall scope")
	}
	checkGatewayAction(t, options{verb: "freeze", yes: true, confirmationID: "whole"}, "Freeze", g)
	for _, o := range []options{{verb: "confirm-capabilities", yes: true}, {verb: "freeze", group: "blue", yes: true, confirmationID: "whole"}, {verb: "freeze", group: "Firewall"}, {verb: "freeze", firewall: true}, {verb: "resume", yes: true}, {verb: "retire", yes: true, incidents: []string{"permit"}}} {
		checkGatewayAction(t, o, "", g)
	}
	g.Status.ExternalIPGroups[0].GroupID = "blue-2"
	checkGatewayAction(t, options{verb: "freeze", group: "blue"}, "", g)
	g.Generation++
	checkGatewayAction(t, options{verb: "freeze"}, "", g)
	g.Status.ObservedGeneration++
	g.UID = "recreated"
	checkGatewayAction(t, options{verb: "confirm-capabilities"}, "", g)
}

func TestGatewayIncidentSelection(t *testing.T) {
	g := actionGatewayFixture()
	s, p := checkGatewayAction(t, options{verb: "resume"}, "Resume", g)
	if s.IncidentID != "incident" || !strings.Contains(p, "PortViolation") {
		t.Fatal("missing pause details")
	}
	g.Status.Incidents = append(g.Status.Incidents, api.PauseIncident{ID: "other", Reason: "VerificationRequired"})
	checkGatewayAction(t, options{verb: "resume"}, "", g)
	checkGatewayAction(t, options{verb: "resume", incidents: []string{"other"}}, "Resume", g)
	g.Status.Isolation = &api.Isolation{ID: "old", Term: "leader/term", Round: "r", Operations: []string{"op-1"}}
	g.Status.PendingRound = "r"
	g.Status.RoundTerm = "leader/term"
	o := options{verb: "confirm-isolation", yes: true, incidents: []string{"old"}}
	_, p = checkGatewayAction(t, o, "ConfirmIsolation", g)
	if !strings.Contains(p, "leader/term") || !strings.Contains(p, "op-1") {
		t.Fatal("missing isolation scope")
	}
	checkGatewayAction(t, options{verb: "confirm-isolation", yes: true, incidents: []string{"incident"}}, "", g)
	g.Status.PendingRound = "changed"
	checkGatewayAction(t, o, "", g)
}

func TestGatewayRetirePreflight(t *testing.T) {
	g := actionGatewayFixture()
	o := options{verb: "retire", yes: true, incidents: []string{"incident"}}
	m := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "prod"}, Spec: api.NATMappingSpec{Gateway: "edge"}}
	_, p := checkGatewayAction(t, o, "Retire", g, m)
	for _, k := range []string{"edge.example:443", "prod/web", "不可恢复"} {
		if !strings.Contains(p, k) {
			t.Fatalf("missing %s", k)
		}
	}
	a := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "pending"}, Spec: api.NATGatewayActionSpec{Gateway: "edge"}}
	checkGatewayAction(t, o, "", g, a)
	m.Status.CleanupReviews = []api.CleanupReview{{}}
	checkGatewayAction(t, o, "", g, m)
	g.Status.PendingRound = "r"
	checkGatewayAction(t, o, "", g)
}

func TestGatewayRetirementProjection(t *testing.T) {
	g := actionGatewayFixture()
	g.Status.DeviceRetiring = true
	checkGatewayAction(t, options{verb: "resume"}, "", g)
	checkGatewayAction(t, options{verb: "retire"}, "Retire", g)
	for _, tc := range []struct {
		status     api.NATGatewayStatus
		inProgress bool
		advice     string
	}{
		{api.NATGatewayStatus{DeviceRetiring: true}, true, "整台网关"},
		{api.NATGatewayStatus{DeviceRetiring: true, Paused: true}, true, "勿提交恢复"},
		{api.NATGatewayStatus{Retiring: true}, true, "查询原退役操作"},
		{api.NATGatewayStatus{DeviceRetiring: true, Retired: true}, false, "已完成退役"},
	} {
		g.Status = tc.status
		g.Status.ObservedGeneration, g.Status.GatewayUID = g.Generation, string(g.UID)
		list, detail := gatewayView(g, false), gatewayView(g, true)
		advice, _ := detail["advice"].(string)
		if list["retiring"] != tc.inProgress || detail["retiring"] != tc.inProgress || detail["deviceRetiring"] != g.Status.DeviceRetiring || list["retired"] != g.Status.Retired || !strings.Contains(advice, tc.advice) {
			t.Errorf("unexpected gateway view %v, advice %q", list, advice)
		}
	}
}
