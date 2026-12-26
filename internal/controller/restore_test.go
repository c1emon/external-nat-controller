//go:build integration

package controller

import (
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"testing"
)

func TestRestoreLostResponse(t *testing.T) {
	e, g, a, db, p, d := fixture(t, "Independent")
	ctx := t.Context()
	id := p.Mapping.MappingID
	v := db[string(a.UID)].Entries[id]
	step := func(allow bool) {
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			if allow {
				f.Decisions[id] = "Allow"
			} else {
				f.Decisions[id] = "Deny"
			}
			v.inspect(f.Observation, true)
			if err := e.changedRecord(ctx, db[string(a.UID)]); err != nil {
				return err
			}
			return e.submit(ctx, cl, g, db, a, v, f, func() bool { return true })
		})
		must(t, err)
	}
	step(true)
	step(true)
	old := v.Version
	if old == "" || len(v.History) != 1 || !d.Stop(id) {
		t.Fatal("setup")
	}
	first := v.History[0].AppliedAt
	step(false)
	if v.Version != old || v.Phase != "Stopped" || v.Cleaning || v.Op.Kind != "Create" {
		t.Fatal("local denial")
	}
	d.DropNextApply()
	step(true)
	if v.Op.Kind != "Restore" || !v.Op.Pending || v.Version != old {
		t.Fatal("expected pending restore")
	}
	var err error
	db, err = e.recover(ctx)
	must(t, err)
	v = db[string(a.UID)].Entries[id]
	step(true)
	if v.Op.Pending || v.Version == old || v.Phase != "Active" || len(v.History) != 1 || !v.History[0].AppliedAt.After(first) {
		t.Fatal("lost recovery or stale time")
	}
	n := 0
	for _, c := range d.Calls() {
		if c == "apply" {
			n++
		}
	}
	if n != 2 {
		t.Fatal("replay")
	}
}
