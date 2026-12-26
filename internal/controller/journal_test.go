//go:build integration

package controller

import (
	"encoding/json/v2"
	"net/netip"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	coord "k8s.io/api/coordination/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestRecovery(t *testing.T) {
	_, c := localAPI(t)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}, Client: c}
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "demo", Namespace: "default", UID: "one"}}
	g := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "gateway"}}
	r := newRecord(e.Namespace, a, g)
	must(t, e.persist(ctx, r))
	r.UID = string(r.secret.UID)
	must(t, e.persist(ctx, r))
	a.UID = "two"
	must(t, e.persist(ctx, newRecord(e.Namespace, a, g)))
	owner := mapping.Owner{MappingUID: "one", GatewayUID: "gateway", ServiceUID: "web", GroupID: "group"}
	m, err := mapping.Identify(owner, gateway.Mapping{Interface: "wan", Mode: "DNAT", Family: "IPv4", AddressType: "Static", ExternalAddress: "192.0.2.1", TargetAddress: "10.0.0.2", Protocol: "TCP", TargetPort: 443, ExternalPort: 8443})
	must(t, err)
	v := &responsibility{Candidate: mapping.Candidate{Mapping: m, Owner: owner, Reservation: "Independent", Group: "public"}, Generation: 1, Policy: "p", Service: client.ObjectKey{Namespace: "other", Name: "web"}}
	r.Entries[m.MappingID] = v
	must(t, e.persist(ctx, r))
	db, err := e.recover(ctx)
	must(t, err)
	if len(db) != 2 || len(db.Prior("edge")) != 0 {
		t.Fatal("prepared priority")
	}
	now := time.Now().UTC()
	v.Base = "1"
	v.Version = "2"
	v.History = []mapping.History{{EndpointKey: mapping.EndpointKey{MappingID: m.MappingID, MappingVersion: "2", Address: netip.MustParseAddr(m.ExternalAddress), EndpointVersion: "2"}, Entry: mapping.Entry{InvalidatedAt: now}}}
	must(t, e.persist(ctx, r))
	deny := Snapshot{Policy: &mapping.Policy{}}
	if e.revoke(ctx, db, deny) {
		t.Fatal("stale mutation")
	}
	db, err = e.recover(ctx)
	must(t, err)
	if !e.revoke(ctx, db, deny) {
		t.Fatal("persistent denial")
	}
	db, err = e.recover(ctx)
	must(t, err)
	p := db.Prior("edge")
	if len(p) != 1 || !p[0].Cleaning || !p[0].Evidence.History()[0].InvalidatedAt.Equal(now) {
		t.Fatal("lost history")
	}
	s := db["one"].secret.DeepCopy()
	s.UID = "new"
	if _, err = decode(s); err == nil {
		t.Fatal("replacement")
	}
	s = db["one"].secret.DeepCopy()
	delete(s.Data, "journal")
	must(t, c.Update(ctx, s))
	if _, err = e.recover(ctx); err == nil {
		t.Fatal("partial")
	}
	w := &writer{Store: e.Store}
	done := make(chan error, 1)
	go func() { done <- w.Start(ctx) }()
	for deadline := time.Now().Add(5 * time.Second); ; {
		x, leave, err := w.enter(ctx)
		if err == nil {
			if !w.check(x) {
				t.Fatal("writer")
			}
			var l coord.Lease
			must(t, c.Get(ctx, w.key, &l))
			must(t, c.Delete(ctx, &l))
			if w.check(x) || x.Err() == nil {
				t.Fatal("lost lease")
			}
			leave()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no writer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if <-done == nil {
		t.Fatal("unexpected handover")
	}
}

func TestRecoveryFailureRedacts(t *testing.T) {
	e, g, a, db, _, _ := fixture(t, "Independent")
	ctx := t.Context()
	raw, _ := json.Marshal(a.Status)
	if strings.Contains(string(raw), db[string(a.UID)].UID) || a.Status.StartBinding == "" {
		t.Fatal("secret UID in status")
	}
	policy := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: e.Namespace, Name: SnapshotName}, Data: map[string]string{"source": "fixture", "policy.yaml": "defaultFamilies: [IPv4]"}}
	must(t, e.Client.Create(ctx, policy))
	other := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "cross", Namespace: "default"}, Spec: *a.Spec.DeepCopy()}
	other.Spec.ServiceRef.Namespace = "other"
	must(t, e.Client.Create(ctx, other))
	other.Status.Mappings = []api.MappingResult{{Group: "public", TargetAddress: "192.0.2.10"}}
	must(t, e.Client.Status().Update(ctx, other))
	must(t, e.Client.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: e.Namespace, Name: PolicyName}, Data: map[string]string{"policy.yaml": "defaultFamilies: [IPv4]\nvipReservation: {default: Independent}"}}))
	e.Writer = failedWrite{e.Client, false}
	if _, err := e.process(ctx, Batch{}, Options{writeGateway: g.Name}); err == nil {
		t.Fatal("unrecorded revocation")
	}
	e.Writer = e.Client
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(other), other))
	if other.Status.Reason != "ReferenceDenied" || len(other.Status.Mappings) > 0 || e.Read(ctx).Current {
		t.Fatal("failed revocation replaced snapshot or exposed target")
	}
	other.Status.Mappings = []api.MappingResult{{Group: "public", TargetAddress: "192.0.2.10"}}
	must(t, e.Client.Status().Update(ctx, other))
	if _, err := e.process(ctx, Batch{Name: g.Name}, Options{writeGateway: g.Name}); err == nil {
		t.Fatal("missing gateway allowed")
	}
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(other), other))
	if other.Status.Reason != "ReferenceDenied" || len(other.Status.Mappings) > 0 {
		t.Fatal("stale public status on gateway loss")
	}
	other.Status.Mappings = []api.MappingResult{{Group: "public", TargetAddress: "192.0.2.10"}}
	must(t, e.Client.Status().Update(ctx, other))
	must(t, e.Client.Delete(ctx, db[string(a.UID)].secret))
	if _, err := e.process(ctx, Batch{Name: g.Name}, Options{writeGateway: g.Name}); err == nil {
		t.Fatal("missing journal allowed")
	}
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(other), other))
	if other.Status.Reason != "ReferenceDenied" || len(other.Status.Mappings) > 0 {
		t.Fatal("stale public status")
	}
}
