//go:build integration

package controller

import (
	"slices"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func emptyDevice(t *testing.T) (*Engine, *api.NATGateway, *gatewaytest.Device) {
	t.Helper()
	return emptyDeviceWithClaims(t, false)
}

func emptyDeviceWithClaims(t *testing.T, claims bool) (*Engine, *api.NATGateway, *gatewaytest.Device) {
	t.Helper()
	mode := "Independent"
	if claims {
		mode = "Cooperative"
	}
	d := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, d)
	e, g := emptyDeviceWithPeer(t, mode, cfg, auth)
	return e, g, d
}

func emptyDeviceWithPeer(t *testing.T, mode string, cfg gateway.Config, auth gateway.Credentials) (*Engine, *api.NATGateway) {
	t.Helper()
	e := fixtureEngine(t, mode)
	c, ctx := e.Client, t.Context()
	g := setupDevice(t, c, cfg, auth)
	must(t, c.Create(ctx, g))
	must(t, e.mark(ctx, g, true))
	identity(g)
	g.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, g))
	return e, g
}

func drive(t *testing.T, e *Engine, g *api.NATGateway) {
	t.Helper()
	ctx := t.Context()
	var list api.NATGatewayActionList
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(g), g))
	must(t, e.Reader.List(ctx, &list))
	_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Actions: list.Items}, Options{writeGateway: g.Name})
	must(t, err)
}

func TestResumeWithoutJournal(t *testing.T) {
	e, g, d := emptyDevice(t)
	ctx := t.Context()
	d.Incident("one", true)
	drive(t, e, g)
	if !g.Status.Paused || len(g.Status.Incidents) != 1 {
		t.Fatal("pause")
	}
	x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "resume"}, Spec: api.NATGatewayActionSpec{Action: "Resume", Gateway: "edge", IncidentID: api.ActionID(g.Status.Incidents[0].ID)}}
	must(t, e.Client.Create(ctx, x))
	// Crash after durable registration and before the first send.
	g.Status.Incidents[0].ActionUID = string(x.UID)
	g.Status.Incidents[0].Expected = g.Status.Revision
	must(t, e.Client.Status().Update(ctx, g))
	drive(t, e, g)
	if !g.Status.Paused || g.Status.Incidents[0].Expected == "" {
		t.Fatal("lost response must stay pending")
	}
	d.Incident("two", false)
	e = &Engine{Store: e.Store, Client: e.Client, writer: e.writer}
	drive(t, e, g)
	drive(t, e, g)
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(x), x))
	if !g.Status.Paused || len(g.Status.Incidents) != 1 || g.Status.Incidents[0].EventID != "two" || x.Status.Result != "Succeeded" {
		t.Fatal("wrong event", x.Status.Phase, x.Status.Reason)
	}
	n := 0
	for _, v := range d.Calls() {
		if v == "resume" {
			n++
		}
	}
	if n != 1 {
		t.Fatal("replayed")
	}
}

func TestResumeDuringDeviceRetirement(t *testing.T) {
	e := fixtureEngine(t, "Independent")
	ctx, c := t.Context(), e.Client
	g, d := setupRetirementDevice(t, c)
	must(t, c.Create(ctx, g))
	d.Incident("one", false)
	drive(t, e, g)
	id := g.Status.Incidents[0].ID
	create := func(name string) *api.NATGatewayAction {
		t.Helper()
		x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: api.NATGatewayActionSpec{Action: "Resume", Gateway: "edge", IncidentID: api.ActionID(id)}}
		must(t, c.Create(ctx, x))
		return x
	}
	rejected := func(x *api.NATGatewayAction) {
		t.Helper()
		must(t, c.Get(ctx, client.ObjectKeyFromObject(x), x))
		if x.Status.Result != "Failed" || x.Status.Reason != "ResumeRejected" || !g.Status.Paused ||
			len(g.Status.Incidents) != 1 || g.Status.Incidents[0].ID != id || g.Status.Incidents[0].ActionUID != "" ||
			g.Status.PendingAction != "" || slices.Contains(d.Calls(), "resume") {
			t.Fatal("retiring device resumed or left a blocking action")
		}
	}
	// The first retirement observation races the local action binding.
	x := create("concurrent")
	d.retiring.Store(true)
	drive(t, e, g)
	drive(t, e, g)
	rejected(x)
	x = create("late")
	drive(t, e, g)
	rejected(x)

	// A previously registered CAS cannot be forgotten at the same revision.
	x = create("registered")
	item := &g.Status.Incidents[0]
	item.ActionUID, item.Term, item.Expected = string(x.UID), "old", g.Status.Revision
	expected := item.Expected
	must(t, c.Status().Update(ctx, g))
	drive(t, e, g)
	item = &g.Status.Incidents[0]
	if item.Term != "old" || item.Expected != expected || item.ActionUID != string(x.UID) || g.Status.PendingAction != "" {
		t.Fatal("lost in-flight evidence")
	}
	d.Deny(443) // Advance past the registered CAS without resolving the event.
	drive(t, e, g)
	drive(t, e, g)
	rejected(x)
	retire := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "retire"}, Spec: api.NATGatewayActionSpec{Action: "Retire", Gateway: "edge", IncidentID: api.ActionID(id)}}
	must(t, c.Create(ctx, retire))
	drive(t, e, g)
	drive(t, e, g)
	must(t, c.Get(ctx, client.ObjectKeyFromObject(retire), retire))
	if retire.Status.Result != "Failed" || g.Status.Retired || !g.Status.Paused {
		t.Fatal("explicit retirement ignored the remaining device incident")
	}
}

func TestResumeCommittedBeforeDeviceRetirement(t *testing.T) {
	e := fixtureEngine(t, "Independent")
	ctx, c := t.Context(), e.Client
	g, d := setupRetirementDevice(t, c)
	must(t, c.Create(ctx, g))
	d.Incident("one", true)
	drive(t, e, g)
	g.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, g))
	id := api.ActionID(g.Status.Incidents[0].ID)
	x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "lost"}, Spec: api.NATGatewayActionSpec{Action: "Resume", Gateway: "edge", IncidentID: id}}
	must(t, c.Create(ctx, x))
	drive(t, e, g)
	if !slices.Contains(d.Calls(), "resume") || g.Status.Incidents[0].Expected == "" {
		t.Fatal("missing registered CAS")
	}
	// The fixture resolved the device event but lost the response.
	n := len(d.Calls())
	d.retiring.Store(true)
	drive(t, e, g)
	drive(t, e, g)
	must(t, c.Get(ctx, client.ObjectKeyFromObject(x), x))
	if x.Status.Result != "Failed" || !g.Status.DeviceRetiring || !g.Status.Paused || len(g.Status.Incidents) != 1 ||
		g.Status.Incidents[0].ActionUID != "" || slices.Contains(d.Calls()[n:], "resume") {
		t.Fatal("lost response unlocked retirement or blocked explicit Retire")
	}
	retire := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "retire"}, Spec: api.NATGatewayActionSpec{Action: "Retire", Gateway: "edge", IncidentID: id}}
	must(t, c.Create(ctx, retire))
	drive(t, e, g)
	drive(t, e, g)
	must(t, c.Get(ctx, client.ObjectKeyFromObject(retire), retire))
	if retire.Status.Result != "Succeeded" || !g.Status.Retired || g.Status.Paused {
		t.Fatal("explicit retirement did not complete")
	}
}
