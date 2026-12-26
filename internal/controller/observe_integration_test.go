//go:build integration

package controller

import (
	"strconv"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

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
