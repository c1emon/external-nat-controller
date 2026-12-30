package cli

import (
	"bytes"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

func queryFixture(t *testing.T, o options, objects ...client.Object) string {
	t.Helper()
	s := runtime.NewScheme()
	if err := core.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	claim.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objects...).Build()
	var b bytes.Buffer
	if err := query(t.Context(), c, o, &b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "hidden") {
		t.Fatal("disclosed private fields")
	}
	return b.String()
}
func TestQueryMapping(t *testing.T) {
	a := &api.NATMapping{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "id", Generation: 1},
		Spec: api.NATMappingSpec{Mappings: []api.MappingGroup{{Name: "public"}}},
		Status: api.NATMappingStatus{StartedUID: "id", ObservedGeneration: 1, StartBinding: "hidden", Reason: "CapacityExceeded",
			Summary:   &api.MappingSummary{State: "Degraded", Confirmed: 1, Attempted: 1, Waiting: 1, LastCheckedAt: "aggregate", Limit: 1, Listed: 1, Unexpanded: 5, LowerBound: true},
			Decisions: []api.Decision{{MappingID: "id", ClaimState: "Reserved", ReservationMode: "Cooperative", DesiredMode: "Independent"}},
			Mappings:  []api.MappingResult{{MappingID: "id", Waiting: []api.WaitingEntry{{Reason: "Stabilizing"}}, Endpoints: []api.EndpointResult{{PreviouslyConfirmed: true, LastCheckedAt: "individual", RuntimeVerified: "Unknown"}}}}}}
	other := a.DeepCopy()
	other.Namespace = "another"
	o := options{resource: "mapping", verb: "list", namespace: "team", output: "table"}
	s := queryFixture(t, o, a, other)
	if !strings.Contains(s, "1/1") || !strings.Contains(s, "Stabilizing") || strings.Contains(s, "another") || strings.Contains(s, "individual") {
		t.Fatal(s)
	}
	o.all = true
	if !strings.Contains(queryFixture(t, o, a, other), "another") {
		t.Fatal("missing namespace")
	}
	o.expand = true
	for _, o.output = range []string{"json", "yaml"} {
		var rows []view
		b := queryFixture(t, o, a)
		if err := yaml.Unmarshal([]byte(b), &rows); err != nil || len(rows) != 2 {
			t.Fatal(b)
		}
		if rows[0]["lastCheckedAt"] != "individual" || rows[1]["lastCheckedAt"] != nil || rows[1]["reason"] != "Stabilizing" || rows[0]["claimState"] != "Reserved" || rows[0]["reservationMode"] != "Cooperative" || rows[0]["desiredMode"] != "Independent" || rows[0]["requestGroup"] != "public" || rows[1]["incomplete"] != true || rows[1]["lowerBound"] != true || rows[1]["unexpanded"] != float64(5) {
			t.Fatal(rows)
		}
	}
	for _, mutate := range []func(*api.NATMapping){
		func(x *api.NATMapping) { x.Status.StartedUID = "other" },
		func(x *api.NATMapping) { x.Generation++ },
		func(x *api.NATMapping) { x.Status.Reason = "ReferenceDenied" },
		func(x *api.NATMapping) { x.Status.Reason = "PolicyUnknown" },
		func(x *api.NATMapping) {
			now := metav1.Now()
			x.DeletionTimestamp = &now
			x.Finalizers = []string{"test"}
		},
	} {
		x := a.DeepCopy()
		mutate(x)
		for _, opts := range []options{o, {resource: "mapping", verb: "describe", namespace: "team", name: "web", output: "json"}} {
			got := queryFixture(t, opts, x)
			for _, bad := range []string{"individual", "aggregate", "Reserved", "confirmed", "listed", "Degraded", "Stabilizing"} {
				if strings.Contains(got, bad) {
					t.Fatal(got)
				}
			}
		}
	}
}

func TestQueryAdmin(t *testing.T) {
	m := metav1.ObjectMeta{Name: "ext-nat-test", Generation: 1, UID: "id", Annotations: map[string]string{"x": "hidden"}}
	g := &api.NATGateway{ObjectMeta: m, Spec: api.NATGatewaySpec{Host: "hidden", CredentialsRef: "hidden"}, Status: api.NATGatewayStatus{Connection: "hidden", Incidents: []api.PauseIncident{{ID: "incident", Evidence: []string{"hidden"}}}, Conditions: []metav1.Condition{{Message: "hidden"}}, FreezeControls: []api.FreezeControl{{ConfirmationID: "freeze-id"}}, Isolation: &api.Isolation{Operations: []string{"operation-id"}}}}
	a := &api.NATGatewayAction{ObjectMeta: m, Spec: api.NATGatewayActionSpec{Entries: []api.CleanupEntry{{EntryID: "requested"}}}, Status: api.NATGatewayActionStatus{Reason: "raw: hidden", Entries: []api.ActionEntry{{Result: "Failed", Reason: "raw: hidden"}}}}
	const requester = "system:serviceaccount:team:controller"
	c := &claim.VIPReservationClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "ext-nat-d351ebb80da571f1102609f0f7c93a3f38aca2b0de6c01755b1c7690", Generation: 1, UID: "claim", Annotations: map[string]string{"external-nat.clemon.icu/term": "hidden", "external-nat.clemon.icu/mapping": "hidden"}},
		Spec: claim.VIPReservationClaimSpec{
			Requester: requester, Intent: "Reserve", RequestID: "new", VIP: "192.0.2.1", Protocol: "TCP", ServicePort: 80,
			LoadBalancerClass: "incus-lb.clemon.icu/ovn", RequireAllocated: true, ReleasePolicy: "Explicit",
			ServiceRef: &claim.ClaimReference{Namespace: "team", Name: "web", UID: "svc"},
		},
		Status: claim.VIPReservationClaimStatus{RequestID: "old", ObservedGeneration: 1, Result: "Reserved", Reason: "hidden"},
	}
	o := options{verb: "describe", requester: requester}
	for _, o.output = range []string{"table", "json", "yaml"} {
		o.name = m.Name
		o.resource = "gateway"
		b := queryFixture(t, o, g)
		if !strings.Contains(b, "freeze-id") || !strings.Contains(b, "operation-id") {
			t.Fatal(b)
		}
		o.resource = "action"
		b = queryFixture(t, o, a)
		if !strings.Contains(b, "requested") || !strings.Contains(b, "Failed") {
			t.Fatal(b)
		}
		o.name = c.Name
		o.resource = "claim"
		if !strings.Contains(queryFixture(t, o, c), "Pending") {
			t.Fatal("accepted old receipt")
		}
	}
	c.Status.RequestID = "new"
	c.Status.Reason = ""
	o.verb = "list"
	if !strings.Contains(queryFixture(t, o, c), "Reserved") {
		t.Fatal("missing current receipt")
	}
	release := c.DeepCopy()
	release.Spec.Intent = "Release"
	release.Status.Result = "Invalidated"
	if v := claimView(release, true); v["result"] != "Pending" || v["reason"] != nil {
		t.Fatal("displayed a reservation receipt on a release request")
	}
	release.Status.Result = "Released"
	if claimView(release, true)["result"] != "Released" {
		t.Fatal("missing release receipt")
	}

	for _, mutate := range []func(*claim.VIPReservationClaim){
		func(x *claim.VIPReservationClaim) { x.Spec.Requester += "2" },
		func(x *claim.VIPReservationClaim) { x.Name = "ext-nat-other" },
		func(x *claim.VIPReservationClaim) { x.Spec.RequireAllocated = false },
		func(x *claim.VIPReservationClaim) { x.Spec.ServiceRef = nil },
		func(x *claim.VIPReservationClaim) { x.Spec.ServicePort++ },
		func(x *claim.VIPReservationClaim) { delete(x.Annotations, "external-nat.clemon.icu/term") },
		func(x *claim.VIPReservationClaim) { delete(x.Annotations, "external-nat.clemon.icu/mapping") },
	} {
		x := c.DeepCopy()
		mutate(x)
		if got := queryFixture(t, o, x); strings.TrimSpace(got) != "[]" {
			t.Fatal(got)
		}
	}
}

func TestQueryDeletingReviews(t *testing.T) {
	now := metav1.Now()
	a := &api.NATMapping{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "id", Generation: 1, DeletionTimestamp: &now, Finalizers: []string{"test"}},
		Status: api.NATMappingStatus{Reason: "Withdrawn", ObservedGeneration: 1, StartedUID: "id", Summary: &api.MappingSummary{State: "Ready", Confirmed: 1}, CleanupReviews: []api.CleanupReview{{CleanupEntry: api.CleanupEntry{EntryID: "old-entry", IncidentID: "incident"}}}}}
	o := options{verb: "describe", resource: "mapping", name: a.Name, namespace: a.Namespace, output: "json"}
	for _, reason := range []string{"Withdrawn", "ReferenceDenied", "PolicyUnknown"} {
		a.Status.Reason = reason
		got := queryFixture(t, o, a)
		if !strings.Contains(got, "Deleting") || strings.Contains(got, "confirmed") || strings.Contains(got, "entries") || strings.Contains(got, "old-entry") != (reason == "Withdrawn") {
			t.Fatal(got)
		}
	}
	a.Status.Reason = "Withdrawn"
	a.Generation++
	if got := queryFixture(t, o, a); strings.Contains(got, "old-entry") {
		t.Fatal(got)
	}
}

func TestGatewayAccessConfirmation(t *testing.T) {
	g := &api.NATGateway{ObjectMeta: metav1.ObjectMeta{UID: "id", Generation: 1}, Status: api.NATGatewayStatus{GatewayUID: "id", ObservedGeneration: 1}}
	if gatewayView(g, true)["accessConfirmed"] != "False" {
		t.Fatal("missing unconfirmed state")
	}
	g.Status.ConfirmedBy = "hidden"
	if gatewayView(g, true)["accessConfirmed"] != "True" {
		t.Fatal("missing confirmed state")
	}
	g.Generation++
	if gatewayView(g, true)["accessConfirmed"] != "Unknown" {
		t.Fatal("accepted stale confirmation")
	}
}

func TestUnverifiedRoundAdvice(t *testing.T) {
	g := &api.NATGateway{ObjectMeta: metav1.ObjectMeta{UID: "id", Generation: 1},
		Status: api.NATGatewayStatus{GatewayUID: "id", ObservedGeneration: 1, Reason: "UnverifiedRound", Paused: true, PendingRound: "round"}}
	for _, isolation := range []*api.Isolation{nil, {ConfirmedBy: "operator"}} {
		g.Status.Isolation = isolation
		advice, _ := gatewayView(g, true)["advice"].(string)
		if !strings.Contains(advice, "请求已结束") || !strings.Contains(advice, "退避") {
			t.Fatal(advice)
		}
	}
}
