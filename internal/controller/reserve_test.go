//go:build integration

package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"net/http"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"testing"
)

func fixture(t *testing.T, mode string) (*Engine, *api.NATGateway, *api.NATMapping, inventory, mapping.Plan, *gatewaytest.Device) {
	return interceptedFixture(t, mode, nil)
}
func interceptedFixture(t *testing.T, mode string, intercept func(http.ResponseWriter, *http.Request, http.Handler) bool) (*Engine, *api.NATGateway, *api.NATMapping, inventory, mapping.Plan, *gatewaytest.Device) {
	_, c := localAPI(t)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}, Client: c}
	e.writer = &writer{Store: e.Store}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- e.writer.Start(run) }()
	t.Cleanup(func() { cancel(); must(t, <-done) })
	eventually(t, "lease", func() bool {
		_, leave, err := e.writer.enter(ctx)
		if err != nil {
			return false
		}
		leave()
		return true
	})
	d := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == gateway.Root+"apply" {
			var live api.NATGateway
			db, err := e.recover(req.Context())
			found := false
			for _, r := range db {
				for _, v := range r.Entries {
					if v.Op != nil && v.Op.Pending && c.Get(req.Context(), client.ObjectKey{Name: r.Gateway}, &live) == nil && live.Status.PendingRound == v.Op.Round && v.Op.Term == e.writer.term {
						found = true
					}
				}
			}
			if err != nil || !found {
				t.Error("missing write registration")
			}
		}
		if intercept != nil && intercept(w, req, d) {
			return
		}
		d.ServeHTTP(w, req)
	}))
	g := setupDevice(t, c, cfg, auth)
	must(t, c.Create(ctx, g))
	must(t, e.mark(ctx, g, true))
	identity(g)
	g.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, g))
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "demo", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{}}}}
	must(t, c.Create(ctx, a))
	db := inventory{}
	must(t, e.start(ctx, a, g, db, 1))
	owner := mapping.Owner{MappingUID: string(a.UID), GatewayUID: string(g.UID), ServiceUID: "web", Class: "test.example/lb", GroupID: g.Status.ExternalIPGroups[0].GroupID}
	m, err := mapping.Identify(owner, gateway.Mapping{Interface: "wan", Mode: "DNAT", Family: "IPv4", AddressType: "Static", ExternalAddress: "203.0.113.10", TargetAddress: "192.0.2.1", Protocol: "TCP", TargetPort: 443, ExternalPort: 8443})
	must(t, err)
	p := mapping.Plan{Action: mapping.Add, PolicyVersion: "1", Candidate: mapping.Candidate{Mapping: m, Owner: owner, Reservation: mode, Group: "public"}}
	must(t, e.prepare(ctx, db, a, p, func() bool { return true }))
	return e, g, a, db, p, d
}
func TestReserve(t *testing.T) {
	e, _, a, db, p, d := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if x == nil || !v.matches(x) || x.Spec.LoadBalancerClass != "test.example/lb" || e.protected(ctx, v) {
		t.Fatal("reserve")
	}
	x.Status = api.VIPReservationStatus{RequestID: v.RequestID, ObservedGeneration: 2, Result: "Reserved"}
	must(t, e.Client.Status().Update(ctx, x))
	if e.protected(ctx, v) {
		t.Fatal("wrong generation")
	}
	x.Status.ObservedGeneration = 1
	must(t, e.Client.Status().Update(ctx, x))
	if !e.protected(ctx, v) {
		t.Fatal("missing confirmation")
	}
	other := p.Candidate
	other.Owner.ServiceUID = "other"
	other.Mapping.TargetPort++
	if _, ok := db.share(other); ok {
		t.Fatal("replacement")
	}
	x.Status.Result = "Invalidated"
	must(t, e.Client.Status().Update(ctx, x))
	must(t, e.refresh(ctx, db))
	if !v.Cleaning || e.protected(ctx, v) || len(d.Calls()) > 0 {
		t.Fatal("invalidation")
	}
	original := v.RequestID
	v.Withdrawn = true
	must(t, e.persist(ctx, r))
	must(t, e.renew(ctx, r, v, func() bool { return true }))
	if v.RequestID == original || e.protected(ctx, v) {
		t.Fatal("stale confirmation")
	}
}

func TestReserveDeletedBeforeBind(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	v.ReservationUID = ""
	v.ReservationGeneration = 0
	v.Creating = true
	must(t, e.persist(ctx, r))
	must(t, e.Client.Delete(ctx, x))
	must(t, e.refresh(ctx, db))
	if v.Creating || v.ReservationUID != string(x.UID) || v.ReservationGeneration != 2 || e.protected(ctx, v) {
		t.Fatal("lost in-flight reserve")
	}
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	for range 2 {
		must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	}
	if len(r.Entries) != 0 {
		t.Fatal("stuck handoff")
	}
}
