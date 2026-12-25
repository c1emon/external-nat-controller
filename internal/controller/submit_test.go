//go:build integration

package controller

import (
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"testing"
)

func TestSubmit(t *testing.T) {
	e, g, a, db, p, d := fixture(t, "Independent")
	ctx := t.Context()
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	run := func(allow bool) {
		count := 0
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			if f.Reason != "" {
				t.Fatal(f.Reason)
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
	if v.Version == "" || v.Op.Pending || v.Op.Kind != "Create" {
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
