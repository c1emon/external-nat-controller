//go:build integration

package controller

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestCleanupConfirmation(t *testing.T) {
	e, g, a, db, p, _ := interceptedFixture(t, "Independent", func(w http.ResponseWriter, req *http.Request, h http.Handler) bool {
		if req.URL.Path != gateway.Root+"capabilities" {
			return false
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte(`"Read","Write"`), []byte(`"Read"`)))
		return true
	})
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Base = "1"
	v.Version = "2"
	v.Cleaning = true
	v.Op = &operation{Kind: "Create", ID: fresh(), Term: "closed", Round: fresh(), Expected: "1"}
	must(t, e.persist(ctx, r))
	run := func() {
		var acts api.NATGatewayActionList
		must(t, e.Client.Get(ctx, client.ObjectKeyFromObject(a), a))
		must(t, e.Client.Get(ctx, client.ObjectKeyFromObject(g), g))
		must(t, e.Client.List(ctx, &acts))
		_, err := e.process(ctx, Batch{Name: g.Name, Gateway: g, Mappings: []api.NATMapping{*a}, Actions: acts.Items}, Options{writeGateway: g.Name})
		must(t, err)
	}
	run()
	db, err := e.recover(ctx)
	must(t, err)
	v = db[string(a.UID)].Entries[p.Mapping.MappingID]
	if v == nil || v.Review == nil {
		t.Fatal("missing review")
	}
	x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "cleanup"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmMappingCleanup", MappingRef: &api.ObjectReference{Name: api.Name(a.Name), Namespace: api.Name(a.Namespace), UID: api.Name(a.UID)}, Entries: []api.CleanupEntry{{EntryID: api.ActionID(v.Review.EntryID), IncidentID: api.ActionID(v.Review.IncidentID)}, {EntryID: "other", IncidentID: "expired"}}}}
	must(t, e.Client.Create(ctx, x))
	run()
	must(t, e.Client.Get(ctx, client.ObjectKeyFromObject(x), x))
	if x.Status.Result != "PartialSuccess" || len(x.Status.Entries) != 2 || x.Status.Entries[0].Result != "Succeeded" || x.Status.Entries[1].Result != "Failed" {
		t.Fatal(x.Status.Result, x.Status.Reason)
	}
}
func TestRetirePausedGateway(t *testing.T) {
	e, g, d := emptyDevice(t)
	ctx := t.Context()
	d.Incident("one", false)
	drive(t, e, g)
	id := g.Status.Incidents[0].ID
	act := func(name string) *api.NATGatewayAction {
		x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "Retire", IncidentID: api.ActionID(id)}}
		must(t, e.Client.Create(ctx, x))
		drive(t, e, g)
		drive(t, e, g)
		must(t, e.Client.Get(ctx, client.ObjectKeyFromObject(x), x))
		return x
	}
	d.Partial(true)
	if act("blocked").Status.Result != "Failed" || g.Status.Retiring || !g.Status.Paused {
		t.Fatal("unsafe retirement")
	}
	d.Partial(false)
	d.Incident("new", false)
	if act("changed").Status.Result != "Failed" || g.Status.Retiring || !g.Status.Paused {
		t.Fatal("new event during retirement")
	}
	if act("retire").Status.Result != "Succeeded" || !g.Status.Retired || g.Status.Paused {
		t.Fatal("retirement failed")
	}
	n := len(d.Calls())
	drive(t, e, g)
	if len(d.Calls()) != n {
		t.Fatal("retired gateway polled")
	}
}
