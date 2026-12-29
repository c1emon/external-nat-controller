//go:build integration && m2

package controller

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// No WAN or physical gateway. Exercise admission, journal and status checks
// against the repository's in-process TLS device.
func TestP8BOffline(t *testing.T) {
	cfg, c := fixtureAPI(t, "", false, "")
	seedSnapshot(t, c, false)
	l := &labFixture{T: t, ctx: t.Context(), k: c, reads: m2Reads}
	// The in-memory device normally freezes runtime timestamps at Apply.
	// Model one new runtime inspection at restart. Returning a unique
	// timestamp on every Observe would constantly dirty the journal.
	peer := gatewaytest.NewStatic([]string{wan}, "TCP")
	var refreshed atomic.Pointer[time.Time]
	conf, cred := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := refreshed.Load()
		if r.URL.Path != gateway.Root+"observe" || at == nil {
			peer.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		peer.ServeHTTP(rec, r)
		var o gateway.Observation
		if rec.Code != 200 || gateway.Decode(rec.Body.Bytes(), &o, false) != nil {
			w.WriteHeader(500)
			return
		}
		for _, d := range o.Mappings {
			for i := range d.Endpoints {
				d.Endpoints[i].Runtime.CheckedAt = at
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, o); err != nil {
			t.Error(err)
		}
	}))
	dev, err := gateway.New(conf, cred)
	must(t, err)
	t.Cleanup(dev.Close)
	l.device = dev
	_, err = dev.Capabilities(l.ctx)
	must(t, err)
	g := setupDevice(t, c, conf, cred)
	svc, a := p8bObjects(g, 8)
	startManager := func() func() {
		return startLabManager(t, cfg, cfg, Options{Namespace: "default", Controller: "admin", writeGateway: g.Name})
	}
	stop := startManager()
	defer func() { stop() }()
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}})
	l.create(g)
	eventually(t, "confirmation", func() bool {
		must(t, c.Get(l.ctx, client.ObjectKeyFromObject(g), g))
		return g.Status.ConfirmationID != ""
	})
	l.create(&api.NATGatewayAction{ObjectMeta: metav1.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}})
	l.create(svc)
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: p8bVIP}}
	must(t, c.Status().Update(l.ctx, svc))
	l.p8bCreate(a, 8)
	rev := l.p8bCheck(svc, a)
	bad := a.DeepCopy()
	bad.Status.Mappings[0] = bad.Status.Mappings[1]
	if p8bReady(bad, 8) {
		t.Fatal("duplicate port accepted")
	}
	bad = a.DeepCopy()
	bad.Status.Mappings[0].Endpoints[0].RuntimeVerified = "Unknown"
	if p8bReady(bad, 8) {
		t.Fatal("unknown runtime accepted")
	}
	bad = a.DeepCopy()
	bad.Generation++
	if p8bReady(bad, 8) {
		t.Fatal("stale status accepted")
	}
	before := l.p8bStop(stop, g, svc, a, rev)
	now := time.Now().UTC()
	refreshed.Store(&now)
	ctx, cancel := context.WithTimeout(l.ctx, 25*time.Second)
	defer cancel()
	l.ctx = ctx
	defer func() {
		if t.Failed() {
			if c.Get(t.Context(), client.ObjectKeyFromObject(g), g) == nil {
				t.Log("gateway", g.Status.Reason, "pending", g.Status.PendingRound != "", "isolation", g.Status.Isolation != nil)
			}
			if len(a.Status.Decisions) > 0 {
				t.Log("first decision", a.Status.Decisions[0].Reason)
			}
			t.Log("restart diagnostics", len(peer.Calls()), a.Status.Reason, a.Status.Eligible, len(a.Status.Mappings))
		}
	}()
	stop = l.p8bRestart(svc, a, rev, before, startManager)
	l.p8bDelete(a, 8)
	o, err := dev.Observe(l.ctx)
	must(t, err)
	if len(o.Mappings) != 0 || !clearView(o) {
		t.Fatal("unexpected residual state")
	}
}
