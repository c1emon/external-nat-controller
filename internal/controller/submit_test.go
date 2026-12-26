//go:build integration

package controller

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestSubmit(t *testing.T) {
	e, g, a, db, p, d := fixture(t, "Independent")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	checkedCreate := false
	run := func(allow bool) {
		count := 0
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			if f.Reason != "" {
				t.Fatal(f.Reason)
			}
			before := cl.BeforeSend
			cl.BeforeSend = func(ctx context.Context) bool {
				if !before(ctx) {
					return false
				}
				if !v.Cleaning {
					var sec core.Secret
					live := a.DeepCopy()
					must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(a), live))
					must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(r.secret), &sec))
					saved, err := decode(&sec)
					must(t, err)
					entry := saved.Entries[p.Mapping.MappingID]
					if !started(live, saved) || entry == nil || entry.Op == nil || v.Op == nil || entry.Op.ID != v.Op.ID ||
						entry.Op.Kind != "Create" || !entry.Op.Pending || entry.Op.Outcome != "" || entry.Op.Expected != f.Revision {
						t.Fatal("missing registration at send boundary")
					}
					checkedCreate = true
				}
				return true
			}
			return e.submit(ctx, cl, g, db, a, v, f, func() bool { count++; return allow || count == 1 })
		})
		must(t, err)
	}
	run(false)
	if v.Op != nil {
		t.Fatal("aborted")
	}
	run(true)
	if !checkedCreate || v.Version == "" || v.Op.Pending || v.Op.Kind != "Create" {
		t.Fatal("create")
	}
	run(true)
	v.Cleaning = true
	must(t, e.persist(ctx, r))
	run(true)
	if v.Op.Kind != "Delete" || v.Op.Pending || v.Op.Outcome != "Deleted" {
		t.Fatal("delete")
	}
	n := 0
	for _, call := range d.Calls() {
		if call == "apply" {
			n++
		}
	}
	if n != 2 {
		t.Fatal(n)
	}
	if v.CreateOp == nil || v.CreateOp.Kind != "Create" {
		t.Fatal("lost create")
	}
}

func TestFenceUnknownCreate(t *testing.T) {
	t.Run("first", func(t *testing.T) { testFence(t, false) })
	t.Run("lost delete", func(t *testing.T) { testFence(t, true) })
}

func testFence(t *testing.T, lost bool) {
	e, g, a, db, p, _ := fixture(t, "Independent")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
		v.Base = f.Revision
		v.Op = &operation{Kind: "Create", Pending: true, ID: "late", Round: "old", Expected: f.Revision, Term: "old"}
		must(t, e.persist(ctx, r))
		v.withdraw(f.Observation, true)
		if v.Withdrawn {
			t.Fatal("empty observe")
		}
		if lost {
			v.CreateOp = v.Op
			v.Op = &operation{Kind: "Delete", Pending: true, ID: "lost", Round: "old", Expected: f.Revision, Term: "old"}
			must(t, e.persist(ctx, r))
			if !v.needsFence() {
				t.Fatal("lost delete must still fence the original create")
			}
		}
		return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
	})
	must(t, err)
	if v.Withdrawn || v.Op.Kind != "Delete" || v.Op.ID == "lost" || v.CreateOp == nil || !v.CreateOp.Pending {
		t.Fatal("lost fence")
	}
	f, err := e.poll(ctx, g, nil)
	must(t, err)
	v.withdraw(f.Observation, false)
	if v.Withdrawn {
		t.Fatal("writer exclusion")
	}
	v.withdraw(f.Observation, true)
	if !v.Withdrawn || v.CreateOp.Pending {
		t.Fatal("unresolved")
	}
}

func TestDeleteSameRevisionRecovery(t *testing.T) {
	var sends atomic.Int32
	e, g, a, db, p, _ := interceptedFixture(t, "Independent", func(w http.ResponseWriter, req *http.Request, _ http.Handler) bool {
		if req.URL.Path != gateway.Root+"apply" {
			return false
		}
		switch sends.Add(1) {
		case 2:
			panic(http.ErrAbortHandler) // deletion never reaches the device
		case 3:
			var body gateway.ApplyRequest
			if json.UnmarshalRead(req.Body, &body) != nil || len(body.Delete) != 1 {
				t.Error("expected delete")
				return true
			}
			reason := "Busy"
			w.Header().Set("Content-Type", "application/json")
			_ = json.MarshalWrite(w, gateway.Receipt{Header: gateway.Header{APIVersion: "v1", Revision: &body.ExpectedRevision}, Results: []gateway.Result{{MappingID: body.Delete[0], Operation: "Delete", Outcome: "Failed", Reason: &reason}}})
			return true
		}
		return false
	})
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	run := func() {
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			v.inspect(f.Observation, false)
			v.withdraw(f.Observation, true)
			return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
		})
		must(t, err)
	}
	run()
	v.Cleaning = true
	must(t, e.persist(ctx, r))
	run()
	if !v.Op.Pending || v.Withdrawn || !v.deleteDelayed() {
		t.Fatal("lost delete")
	}
	first := v.Op
	time.Sleep(time.Until(first.RetryAfter))
	run()
	if v.Op.ID == first.ID || v.Op.Expected != first.Expected || v.Op.Outcome != "Failed" || !v.Op.Pending {
		t.Fatal("unverified second attempt")
	}
	time.Sleep(time.Until(v.Op.RetryAfter))
	run()
	if v.Op.Outcome != "Deleted" || v.Withdrawn {
		t.Fatal("receipt alone")
	}
	f, err := e.poll(ctx, g, nil)
	must(t, err)
	v.withdraw(f.Observation, true)
	if !v.Withdrawn || sends.Load() != 4 {
		t.Fatal("failed recovery")
	}
}

func TestApplyEnvelopeAndRiskBudget(t *testing.T) {
	var large atomic.Bool
	e, g, a, db, p, d := interceptedFixture(t, "Independent", func(w http.ResponseWriter, req *http.Request, h http.Handler) bool {
		if req.URL.Path != gateway.Root+"apply" || !large.Load() {
			return false
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out gateway.Receipt
		if json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Error("invalid fixture")
		}
		out.Risks = []gateway.Risk{{Scope: "Gateway", Reason: strings.Repeat("x", 600<<10)}}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, out)
		return true
	})
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	run := func() {
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			if !large.Load() {
				b, _ := json.Marshal(gateway.CheckRequest{ExpectedRevision: f.Revision, Candidates: []gateway.Mapping{v.Mapping}})
				f.Capabilities.Limits.MaxRequestBytes = uint64(len(b))
			}
			return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
		})
		must(t, err)
	}
	run()
	run()
	if v.Op != nil || v.Base != "" || v.Rejection != "RequestTooLarge" {
		t.Fatal("registered unsent create")
	}
	for _, call := range d.Calls() {
		if call == "apply" {
			t.Fatal("unexpected device write")
		}
	}
	large.Store(true)
	run()
	fresh, err := e.recover(ctx)
	must(t, err)
	saved := fresh[r.AppUID].Entries[v.Mapping.MappingID]
	if !saved.risky() || !saved.RiskUnknown || saved.Version == "" || saved.Op.Outcome != "Accepted" || !recordFits(r, resultReserve) {
		t.Fatal("unbounded or lost risk")
	}
}

func TestOversizeSkipsToNext(t *testing.T) {
	e, g, a, db, p, d := fixture(t, "Independent")
	ctx := t.Context()
	must(t, e.Client.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: e.Namespace, Name: PolicyName}, Data: map[string]string{"policy.yaml": "defaultFamilies: [IPv4]\nvipReservation: {default: Independent}"}}))
	s := e.sync(ctx, func(Snapshot) bool { return true })
	if !s.Current {
		t.Fatal("policy")
	}
	short := p
	short.Mapping.ExternalPort = 80
	short.Mapping.TargetPort = 80
	var err error
	short.Mapping, err = mapping.Identify(p.Owner, short.Mapping)
	must(t, err)
	must(t, e.prepare(ctx, db, a, short, func() bool { return true }))
	q := mapping.Request{App: a, Gateway: g, Choices: []mapping.Choice{{Options: []mapping.Candidate{p.Candidate}}, {Index: 1, Options: []mapping.Candidate{short.Candidate}}}}
	in := mapping.Input{Gateway: g, Current: true, Requests: []mapping.Request{q}}
	c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db, snap: s, input: in, refs: &authVersions{}}
	_, err = e.managed(ctx, g, in.Requests, c.refs, func(cl *gateway.Client, f mapping.Facts) error {
		b, err := json.Marshal(gateway.ApplyRequest{ExpectedRevision: f.Revision, Upsert: []gateway.Upsert{{Intent: "Create", Mapping: short.Mapping}}, Delete: []string{}})
		must(t, err)
		f.Capabilities.Limits.MaxRequestBytes = uint64(len(b))
		return c.run(ctx, cl, f)
	})
	must(t, err)
	entries := db[string(a.UID)].Entries
	if entries[p.Mapping.MappingID].Op != nil || entries[p.Mapping.MappingID].Rejection != "RequestTooLarge" || entries[short.Mapping.MappingID].Version == "" {
		t.Fatal("independent add blocked")
	}
	n := 0
	for _, call := range d.Calls() {
		if call == "apply" {
			n++
		}
	}
	if n != 1 {
		t.Fatal("wrong apply count")
	}
}
