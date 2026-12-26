//go:build integration

package controller

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	coord "k8s.io/api/coordination/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type partition struct {
	client.Reader
	down atomic.Bool
}

func (p *partition) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if p.down.Load() {
		return errSync
	}
	return p.Reader.Get(ctx, key, obj, opts...)
}

func TestWriterTakeover(t *testing.T) {
	_, cl := localAPI(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &partition{Reader: cl}
	a := &writer{Store: &Store{Namespace: "default", Reader: p, Writer: cl}}
	b := &writer{Store: &Store{Namespace: "default", Reader: cl, Writer: cl}}
	active := func(w *writer) bool {
		c, done, err := w.enter(ctx)
		if err != nil {
			return false
		}
		defer done()
		return w.check(c)
	}
	exited := make(chan error, 2)
	go func() { exited <- a.Start(ctx) }()
	eventually(t, "primary", func() bool { return active(a) })
	go func() { exited <- b.Start(ctx) }()
	time.Sleep(1300 * time.Millisecond)
	if active(b) || !active(a) {
		t.Fatal("two holders")
	}
	old, done, err := a.enter(ctx)
	must(t, err)
	var late coord.Lease
	must(t, cl.Get(ctx, a.key, &late))
	p.down.Store(true)
	if a.check(old) || old.Err() == nil {
		t.Fatal("partition")
	}
	done()
	if <-exited == nil {
		t.Fatal("term not stopped")
	}
	eventually(t, "takeover", func() bool { return active(b) })
	p.down.Store(false)
	if active(a) || a.term == b.term || cl.Update(ctx, &late) == nil {
		t.Fatal("old holder resumed")
	}
	cancel()
	must(t, <-exited)
}

func TestHistoricalRound(t *testing.T) {
	e, g, d := emptyDevice(t)
	ctx := t.Context()
	s := &g.Status
	s.PendingRound = fresh()
	s.RoundTerm = "old"
	s.Incidents = []api.PauseIncident{{ID: fresh(), EventID: "old-event", Reason: "PortViolation", ActionUID: "old-action", Term: s.RoundTerm, Expected: "9"}}
	s.Paused = true
	must(t, e.Client.Status().Update(ctx, g))
	_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g}, Options{})
	must(t, err)
	if err := e.finish(ctx, g, closure{uid: string(g.UID), connection: s.Connection, id: s.PendingRound}); err == nil {
		t.Fatal("late old closure")
	}
	if g.Status.Isolation == nil || len(d.Calls()) != 0 {
		t.Fatal("unfenced")
	}
	id := g.Status.Isolation.ID
	x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "isolate"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmIsolation", IncidentID: api.ActionID(id)}}
	must(t, e.Client.Create(ctx, x))
	drive(t, e, g)
	if g.Status.Isolation == nil || g.Status.Isolation.ConfirmedBy != string(x.UID) || len(d.Calls()) != 0 {
		t.Fatal("confirmation bypassed retry verification")
	}
	yes := true
	untilTime := time.Now().Add(time.Minute)
	proof := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: "external-nat-round-" + s.PendingRound, Namespace: "default"}, Immutable: &yes, Data: map[string]string{"gatewayUID": string(g.UID), "connection": s.Connection, "term": s.RoundTerm, "round": s.PendingRound, "allUntil": untilTime.Format(time.RFC3339Nano), "writeUntil": "none", "ended": "true"}}
	must(t, e.Client.Create(ctx, proof))
	drive(t, e, g)
	if s.PendingRound != "" || s.Isolation != nil || until(s.AllUntil).Before(untilTime) || len(d.Calls()) != 0 {
		t.Fatal("deadline or round")
	}
}
