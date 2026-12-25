//go:build integration

package controller

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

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

type deniedReserve struct {
	client.Writer
	err   error
	calls int
}

func (w *deniedReserve) Create(ctx context.Context, o client.Object, opts ...client.CreateOption) error {
	if _, ok := o.(*api.VIPReservation); ok {
		w.calls++
		return w.err
	}
	return w.Writer.Create(ctx, o, opts...)
}
func TestReserveDefinitiveRejection(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Independent")
	ctx := t.Context()
	r := db[string(a.UID)]
	delete(r.Entries, p.Mapping.MappingID)
	must(t, e.persist(ctx, r))
	p.Reservation = "Cooperative"
	w := &deniedReserve{Writer: e.Writer, err: apierrors.NewForbidden(api.GroupVersion.WithResource("vipreservations").GroupResource(), "test", errors.New("no access"))}
	e.Writer = w
	prepare := func() error { return e.prepare(ctx, db, a, p, func() bool { return true }) }
	must(t, prepare())
	v := r.Entries[p.Mapping.MappingID]
	if v.Creating || v.RetryAfter.IsZero() {
		t.Fatal("definitive refusal")
	}
	must(t, prepare())
	if w.calls != 1 {
		t.Fatal("no backoff")
	}
	v.RetryAfter = time.Time{}
	w.err = context.DeadlineExceeded
	if prepare() == nil || !v.Creating {
		t.Fatal("unknown arrival")
	}
	must(t, prepare())
	if w.calls != 2 {
		t.Fatal("duplicate create")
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

func TestRecheckBlocksRelease(t *testing.T) {
	t.Run("changed first revision", func(t *testing.T) { testUnsafeRead(t, 1) })
	t.Run("second read risk", func(t *testing.T) { testUnsafeRead(t, 2) })
}
func testUnsafeRead(t *testing.T, onRead int32) {
	var reads atomic.Int32
	e, g, a, db, p, _ := interceptedFixture(t, "Cooperative", func(w http.ResponseWriter, req *http.Request, h http.Handler) bool {
		switch req.URL.Path {
		case gateway.Root + "check":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","revision":"10","results":[]}`))
			return true
		case gateway.Root + "observe":
			if reads.Add(1) == onRead {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				var o gateway.Observation
				if json.Unmarshal(rec.Body.Bytes(), &o) != nil {
					t.Error("fixture")
				}
				o.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "UnexpectedTarget"}}
				if onRead == 1 {
					rev := "11"
					o.Revision = &rev
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.MarshalWrite(w, o)
				return true
			}
		}
		return false
	})
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db}
	f, err := e.managed(ctx, g, candidates(), &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error { return c.run(ctx, cl, f) })
	if err != nil || !f.InvalidatedRead || f.Additional == nil || len(f.Additional.Risks) != 1 {
		t.Fatal("unsafe refresh")
	}
	must(t, c.exit(ctx, f))
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if !v.RiskUnknown || !releasing(x) || x.Spec.Intent != "Reserve" {
		t.Fatal("release after invalidated read")
	}
}

func TestReleaseDeletionBeforeHandoff(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	x.Spec.RequestID = api.Name(releaseID(x))
	x.Spec.Intent = "Release"
	must(t, e.Client.Update(ctx, x))
	must(t, e.Client.Delete(ctx, x))
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	must(t, e.refresh(ctx, db))
	must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	if len(r.Entries) != 0 {
		t.Fatal("stuck Release")
	}
	x, err = e.reservation(ctx, p.Candidate)
	must(t, err)
	if x.Generation != 3 || x.DeletionTimestamp == nil {
		t.Fatal("fixture")
	}
	x.Status = api.VIPReservationStatus{ObservedGeneration: 2, RequestID: string(x.Spec.RequestID), Result: "Released"}
	must(t, e.Client.Status().Update(ctx, x))
	must(t, e.released(ctx, db, "edge"))
	x, err = e.reservation(ctx, p.Candidate)
	must(t, err)
	if x == nil {
		t.Fatal("stale LB ack")
	}
	x.Status.ObservedGeneration = 3
	must(t, e.Client.Status().Update(ctx, x))
	must(t, e.released(ctx, db, "edge"))
	x, err = e.reservation(ctx, p.Candidate)
	must(t, err)
	if x != nil {
		t.Fatal("retained")
	}
}

func TestRenewDeletionBeforeBind(t *testing.T) {
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.Invalidated = true
	v.Withdrawn = true
	v.RenewID = fresh()
	must(t, e.persist(ctx, r))
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	x.Spec.RequestID = api.Name(v.RenewID)
	must(t, e.Client.Update(ctx, x))
	must(t, e.Client.Delete(ctx, x))
	db, err = e.recover(ctx)
	must(t, err)
	must(t, e.refresh(ctx, db))
	got := db[string(a.UID)].Entries[p.Mapping.MappingID]
	if got.ReservationGeneration != 3 || got.RequestID != v.RenewID || e.protected(ctx, got) {
		t.Fatal("unbound renewal")
	}
}

func TestHistoryOnReadFailure(t *testing.T) {
	e, g, a, db, p, d := fixture(t, "Independent")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
		return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
	})
	must(t, err)
	good, err := e.poll(ctx, g, nil)
	must(t, err)
	v.inspect(good.Observation, true)
	must(t, e.changedRecord(ctx, r))
	d.FailNextObserve()
	f, err := e.poll(ctx, g, nil)
	must(t, err)
	if !f.Failed {
		t.Fatal("expected lost observe")
	}
	q := mapping.Request{App: a, Gateway: g, Choices: []mapping.Choice{{Options: []mapping.Candidate{p.Candidate}}}}
	check := func(f mapping.Facts, wantApplied, wantRuntime string) {
		t.Helper()
		in := mapping.Input{Current: true, Gateway: g, Requests: []mapping.Request{q}, Old: db.Prior(g.Name), Facts: f}
		plans := in.Plans()
		for _, pl := range plans {
			if pl.Index >= 0 && pl.Action != mapping.Wait {
				t.Fatal("unsafe plan")
			}
		}
		s := e.results(ctx, q, plans, db, f, true)
		if len(s.Mappings) != 1 || len(s.Mappings[0].Endpoints) != 1 {
			t.Fatal("lost history")
		}
		h := s.Mappings[0].Endpoints[0]
		if h.Applied != wantApplied || h.RuntimeVerified != wantRuntime || h.LastAppliedAt == "" || h.LastCheckedAt == "" {
			t.Fatalf("applied=%s runtime=%s", h.Applied, h.RuntimeVerified)
		}
	}
	check(f, "True", "Unknown")
	risk := good
	risk.Observation.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "UnexpectedTarget"}}
	v.checkRisk(risk, true)
	v.inspect(risk.Observation, false)
	check(risk, "Unknown", "Unknown")
	check(f, "Unknown", "Unknown")
	v.mergeRisks(risk.Observation.Risks)
	partial := good
	partial.Observation.Coverage.Runtime = false
	v.checkRisk(partial, true)
	if !v.risky() {
		t.Fatal("partial cleared risk")
	}
	v.checkRisk(good, true)
	if v.risky() {
		t.Fatal("clean view failed to clear risk")
	}
	check(f, "True", "Unknown")
	n, err := strconv.Atoi(good.Revision)
	must(t, err)
	rev := strconv.Itoa(n + 1)
	changed := good.Observation
	changed.Revision = &rev
	changed.Mappings[0].Endpoints[0].Runtime.Result = "Missing"
	c := cycle{Engine: e, batch: Batch{Name: g.Name, Gateway: g}, db: db}
	must(t, c.run(ctx, nil, mapping.Facts{InvalidatedRead: true, Additional: &changed}))
	db, err = e.recover(ctx)
	must(t, err)
	check(f, "False", "False")
}

func TestFirstReadBlocksRelease(t *testing.T) {
	e, g, a, db, p, _ := fixture(t, "Cooperative")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.Cleaning = true
	v.withdraw(gateway.Observation{}, true)
	must(t, e.persist(ctx, r))
	must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	f, err := e.poll(ctx, g, nil)
	must(t, err)
	risk := f
	risk.Observation.Risks = []gateway.Risk{{Scope: "Gateway", Reason: "UnexpectedTarget"}}
	v.checkRisk(risk, true)
	must(t, e.changedRecord(ctx, r))
	db, err = e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	v.checkRisk(mapping.Facts{}, true)
	must(t, e.handoff(ctx, db, r, v, gateway.Observation{}, nil))
	x, err := e.reservation(ctx, p.Candidate)
	must(t, err)
	if !v.risky() || x.Spec.Intent != "Reserve" {
		t.Fatal("released offline")
	}
	v.checkRisk(f, true)
	must(t, e.changedRecord(ctx, r))
	must(t, e.handoff(ctx, db, r, v, f.Observation, nil))
	x, err = e.reservation(ctx, p.Candidate)
	must(t, err)
	if x.Spec.Intent != "Release" {
		t.Fatal("still blocked after complete read")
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
