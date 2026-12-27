//go:build integration

package controller

import (
	"context"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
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
	_, c := localAPIAt(t, "", claims)
	ctx := t.Context()
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}, Client: c}
	if claims {
		e.ClaimAccess, e.Controller = true, fixtureController
	}
	e.writer = &writer{Store: e.Store}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- e.writer.Start(run) }()
	t.Cleanup(func() { cancel(); must(t, <-done) })
	eventually(t, "writer", func() bool {
		_, leave, err := e.writer.enter(ctx)
		if err != nil {
			return false
		}
		leave()
		return true
	})
	d := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, d)
	g := setupDevice(t, c, cfg, auth)
	must(t, c.Create(ctx, g))
	must(t, e.mark(ctx, g, true))
	identity(g)
	g.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, g))
	return e, g, d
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
