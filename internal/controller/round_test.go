//go:build integration

package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"fmt"
	"net/http"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sync/atomic"
	"testing"
	"time"
)

type faulty struct {
	client.Client
	mode string
}
type faultWriter struct {
	client.SubResourceWriter
	f *faulty
}

func (f *faulty) Status() client.SubResourceWriter { return faultWriter{f.Client.Status(), f} }
func (w faultWriter) Update(ctx context.Context, o client.Object, opts ...client.SubResourceUpdateOption) error {
	begin := o.(*api.NATGateway).Status.PendingRound != ""
	if begin && w.f.mode == "register" || !begin && w.f.mode == "save" {
		return errSync
	}
	if !begin && w.f.mode == "conflict" {
		w.f.mode = ""
		return errSync
	}
	if e := w.SubResourceWriter.Update(ctx, o, opts...); e != nil {
		return e
	}
	if w.f.mode == "lost" {
		return errSync
	}
	return nil
}
func TestRound(t *testing.T) {
	_, c := localAPI(t)
	ctx := t.Context()
	d := gatewaytest.New()
	var calls, mode atomic.Int32
	key := client.ObjectKey{Name: "edge"}
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var live api.NATGateway
		if c.Get(ctx, key, &live) != nil || live.Status.PendingRound == "" {
			t.Error("no registration")
		}
		if mode.Load() > 0 {
			scope := "Write"
			if mode.Load() == 2 {
				scope = "All"
			}
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(503)
			fmt.Fprintf(w, `{"apiVersion":"v1","revision":"10","error":{"code":"Unavailable","retryScope":"%s"}}`, scope)
			return
		}
		d.ServeHTTP(w, r)
	}))
	g := setupDevice(t, c, cfg, auth)
	must(t, c.Create(ctx, g))
	identity(g)
	must(t, c.Status().Update(ctx, g))
	f := &faulty{Client: c, mode: "register"}
	e := &Engine{Store: &Store{Reader: c, Namespace: "default"}, Client: f}
	if _, err := e.poll(ctx, g, nil); err == nil || calls.Load() != 0 {
		t.Fatal("unregistered call")
	}
	f.mode = "lost"
	facts, err := e.poll(ctx, g, candidates())
	must(t, err)
	if facts.Reason != "" || len(facts.Decisions) != 2 || g.Status.PendingRound != "" {
		t.Fatal(facts.Reason, d.Calls())
	}
	mode.Store(1)
	f.mode = "conflict"
	_, err = e.poll(ctx, g, nil)
	must(t, err)
	if !until(g.Status.WriteUntil).After(time.Now()) {
		t.Fatal("write restriction")
	}
	f.mode = "save"
	mode.Store(2)
	if _, err = e.poll(ctx, g, nil); err == nil {
		t.Fatal("lost restriction")
	}
	n := calls.Load()
	e = &Engine{Store: &Store{Reader: c, Namespace: "default"}, Client: c}
	must(t, c.Get(ctx, key, g))
	facts, err = e.poll(ctx, g, nil)
	must(t, err)
	if facts.Reason != "UnverifiedRound" || calls.Load() != n || !locked(g.Status) {
		t.Fatal("restart")
	}
	verified := closure{string(g.UID), g.Status.Connection, g.Status.PendingRound, gateway.Backoff{All: time.Now().Add(500 * time.Millisecond)}}
	stale := verified
	stale.id = fresh()
	if e.finish(ctx, g, stale) == nil {
		t.Fatal("stale")
	}
	must(t, e.finish(ctx, g, verified))
	_, err = e.poll(ctx, g, nil)
	must(t, err)
	if calls.Load() != n || !until(g.Status.WriteUntil).After(until(g.Status.AllUntil)) {
		t.Fatal("shortened")
	}
	time.Sleep(time.Until(until(g.Status.AllUntil)) + 10*time.Millisecond)
	mode.Store(0)
	facts, err = e.poll(ctx, g, nil)
	must(t, err)
	if facts.Capabilities.Compatibility != "Full" || calls.Load() <= n {
		t.Fatal("no read after expiry")
	}
}
