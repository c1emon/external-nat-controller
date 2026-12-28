//go:build integration

package controller

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A crash after the first preparation leaves a valid Secret, but no device
// declaration. Adding a static address then doubles the request without
// changing NATMapping.generation. Check the actual wire calls across rounds.
func TestPreparedExpansionCapacity(t *testing.T) {
	ctx := t.Context()
	var loseRestore atomic.Bool
	e, g, a, db, _, device := unpreparedFixture(t, "Independent", func(_ http.ResponseWriter, req *http.Request, _ http.Handler) bool {
		if req.URL.Path == gateway.Root+"apply" && loseRestore.Swap(false) {
			panic(http.ErrAbortHandler) // No effect; same revision when retried.
		}
		return false
	})
	admin := fixtureAdmin(e)
	var policy core.ConfigMap
	must(t, admin.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: PolicyName}, &policy))
	policy.Data["policy.yaml"] += "\nmaxMappingsPerResource: 512"
	must(t, admin.Update(ctx, &policy))
	snap := e.sync(ctx, func(Snapshot) bool { return true })
	if !snap.Current || snap.Policy.MappingLimit() != 512 {
		t.Fatal("test policy unavailable")
	}
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: a.Namespace},
		Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, AllocateLoadBalancerNodePorts: new(bool)}}
	for i := range 150 {
		svc.Spec.Ports = append(svc.Spec.Ports, core.ServicePort{Name: fmt.Sprintf("p%d", i), Protocol: "TCP", Port: int32(443 + i)})
	}
	must(t, admin.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	must(t, admin.Status().Update(ctx, svc))
	ports, external := intstr.FromString("443-592"), intstr.FromString("8443-8592")
	a.Spec.Mappings[0] = api.MappingGroup{ServicePorts: &ports, ExternalPorts: &external}
	must(t, admin.Update(ctx, a))
	r := e.resolve(ctx, a, g, snap.Policy)
	if r.LogicalCount != 150 || len(r.Choices) != 150 || !e.capacity(ctx, a, 150) || e.capacity(ctx, a, 300) {
		t.Fatalf("unexpected initial request: count=%d reason=%s", r.LogicalCount, r.Reason)
	}
	p := mapping.Plan{Action: mapping.Add, Candidate: r.Choices[0].Options[0], PolicyVersion: snap.Version}
	must(t, e.reserveEntry(ctx, db, a, p, 150, func() bool { return true }))
	id := p.Mapping.MappingID
	uid := db[string(a.UID)].UID
	run := func() *responsibility {
		t.Helper()
		_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Mappings: []api.NATMapping{*a}}, Options{writeGateway: g.Name})
		must(t, err)
		must(t, admin.Get(ctx, client.ObjectKeyFromObject(a), a))
		must(t, admin.Get(ctx, client.ObjectKeyFromObject(g), g))
		db, err := e.recover(ctx)
		must(t, err)
		rec := db[string(a.UID)]
		if rec == nil || rec.UID != uid || len(rec.Entries) != 1 || rec.Entries[id] == nil {
			t.Fatal("original preparation lost or expanded")
		}
		return rec.Entries[id]
	}
	g.Spec.ExternalIPGroups[0].Addresses = append(g.Spec.ExternalIPGroups[0].Addresses, "203.0.113.11")
	must(t, admin.Update(ctx, g))
	for range 2 {
		v := run()
		s := a.Status.Summary
		if v.Op != nil || v.Cleaning || slices.Contains(device.Calls(), "apply") || a.Status.Reason != "CapacityExceeded" ||
			s == nil || s.Limit != 512 || s.Listed != 1 || s.Unexpanded != 299 || s.LowerBound ||
			len(a.Status.Decisions) != 1 || a.Status.Decisions[0].Eligible == "True" {
			t.Fatalf("over-budget expansion: reason=%s summary=%+v", a.Status.Reason, s)
		}
	}
	g.Spec.ExternalIPGroups[0].Addresses = g.Spec.ExternalIPGroups[0].Addresses[:1]
	must(t, admin.Update(ctx, g))
	created := run()
	if created.Version == "" || created.Op == nil || created.Op.Pending || !slices.Contains(device.Calls(), "apply") {
		t.Fatal("shrink did not unblock the original preparation")
	}
	g.Spec.ExternalIPGroups[0].Addresses = append(g.Spec.ExternalIPGroups[0].Addresses, "203.0.113.11")
	must(t, admin.Update(ctx, g))
	before := len(device.Calls())
	if v := run(); v.Version != created.Version || v.Cleaning || slices.Contains(device.Calls()[before:], "apply") ||
		a.Status.Reason != "CapacityExceeded" || len(a.Status.Mappings) != 1 || a.Status.Mappings[0].Eligible != "True" {
		t.Fatal("storage limit displaced or disabled an established mapping")
	}
	if !device.Stop(id) {
		t.Fatal("missing declaration on fixture")
	}
	loseRestore.Store(true)
	lost := run()
	if loseRestore.Load() || lost.Op == nil || lost.Op.Kind != "Restore" || !lost.Op.Pending || lost.Version != created.Version {
		t.Fatal("over-budget expansion blocked restoration of the owned stopped version")
	}
	fault := "example.com/Unavailable"
	svc.Status.LoadBalancer.Ingress[0].Ports = []core.PortStatus{{Port: 443, Protocol: "TCP", Error: &fault}}
	must(t, admin.Status().Update(ctx, svc))
	if v := run(); !v.Op.Pending || v.Op.Round != lost.Op.Round || slices.Contains(device.Calls()[before:], "apply") {
		t.Fatal("pending restoration bypassed a new Service port error")
	}
	svc.Status.LoadBalancer.Ingress[0].Ports = nil
	must(t, admin.Status().Update(ctx, svc))
	restored := run()
	if restored.Op == nil || restored.Op.Kind != "Restore" || restored.Op.ID != lost.Op.ID ||
		!restored.Op.Rechecked || restored.Op.Pending || restored.Version == created.Version {
		t.Fatal("same-revision restoration did not settle under the original identity")
	}
	before = len(device.Calls())
	if v := run(); v.Version != restored.Version || slices.Contains(device.Calls()[before:], "apply") ||
		a.Status.Reason != "CapacityExceeded" || a.Status.Summary.Unexpanded != 299 {
		t.Fatal("restoration allowed unrelated expansion or did not converge")
	}
	ports, external = intstr.FromString("444-592"), intstr.FromString("8444-8592")
	a.Spec.Mappings[0] = api.MappingGroup{ServicePorts: &ports, ExternalPorts: &external}
	must(t, admin.Update(ctx, a))
	if v := run(); v.Op == nil || v.Op.Kind != "Delete" || !v.Cleaning || !slices.Contains(device.Calls()[before:], "apply") {
		t.Fatal("still over budget after removing a port: withdrawal must proceed")
	}
}

func TestStagedCapacityIsolation(t *testing.T) {
	ctx := t.Context()
	e, g, a, db, p, device := fixture(t, "Independent")
	b := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "peer", Namespace: a.Namespace}, Spec: a.Spec}
	must(t, e.Client.Create(ctx, b))
	must(t, e.start(ctx, b, g, db, 1))
	other := p
	other.Owner.MappingUID = string(b.UID)
	other.Mapping.TargetPort, other.Mapping.ExternalPort = 80, 80
	var err error
	other.Mapping, err = mapping.Identify(other.Owner, other.Mapping)
	must(t, err)
	must(t, e.prepareReservation(ctx, db, b, other, func() bool { return true }))
	if other.Mapping.MappingID < p.Mapping.MappingID {
		p, other, a, b = other, p, b, a
	}
	// Only the first ID's registration crosses the storage boundary.
	rec := db[string(a.UID)]
	first := rec.Entries[p.Mapping.MappingID]
	data, err := encode(rec.journal)
	must(t, err)
	room := 32768 + 1536 + 64
	first.Policy += strings.Repeat("x", (1<<20)-len(data["journal"])-len(data["checksum"])-room)
	must(t, e.persist(ctx, rec))
	snap := e.Read(ctx)
	request := func(app *api.NATMapping, plan mapping.Plan) mapping.Request {
		return mapping.Request{App: app, Gateway: g, Policy: snap.Policy, Choices: []mapping.Choice{{Options: []mapping.Candidate{plan.Candidate}}}}
	}
	for i := range 2 {
		c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db, snap: snap, refs: &authVersions{}, writeEnabled: true,
			input: mapping.Input{Gateway: g, Current: true, Old: db.Prior(g.Name), Requests: []mapping.Request{request(a, p), request(b, other)}}}
		_, err := e.managed(ctx, g, c.input.Requests, c.refs, func(cl *gateway.Client, f mapping.Facts) error {
			return c.run(ctx, cl, f)
		})
		must(t, err)
		if !c.input.Requests[0].OverLimit || c.input.Requests[1].OverLimit || first.Op != nil || first.Base != "" ||
			db[string(b.UID)].Entries[other.Mapping.MappingID].Version == "" || c.submitted != (i == 0) {
			t.Fatal("a local registration failure blocked another owner or escaped rollback")
		}
		if !c.submitted {
			must(t, c.publishPlans(ctx, nil))
			if a.Status.Reason != "CapacityExceeded" || a.Status.Summary == nil || a.Status.Summary.Listed != 1 {
				t.Fatal("staging capacity failure was not published")
			}
		}
	}
	sends := 0
	for _, call := range device.Calls() {
		if call == "apply" {
			sends++
		}
	}
	if sends != 1 {
		t.Fatal("unexpected dispatch count", sends)
	}
}
