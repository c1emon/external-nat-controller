package gatewaytest

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestDevice(t *testing.T) {
	ctx := t.Context()
	d := New()
	d.Deny(80)
	cfg, auth := TLS(t, d)
	c, err := g.New(cfg, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cap, err := c.Capabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := g.Mapping{MappingID: "a", Interface: "wan", Mode: "DNAT", Family: "IPv4", Protocol: "TCP", AddressType: "Static", ExternalAddress: "100.64.0.1", ExternalPort: 8443, TargetAddress: "10.0.0.1", TargetPort: 443}
	bad := m
	bad.MappingID = "b"
	bad.TargetPort = 80
	checks, err := c.Check(ctx, g.CheckRequest{ExpectedRevision: *cap.Revision, Candidates: []g.Mapping{bad, m}})
	if err != nil || checks.Results[0].Decision != "Deny" || checks.Results[1].Decision != "Allow" {
		t.Fatal(checks, err)
	}
	in := g.ApplyRequest{ExpectedRevision: *cap.Revision, Upsert: []g.Upsert{{Intent: "Create", Mapping: m}}, Delete: []string{}}
	d.DropNextApply()
	if _, err := c.Apply(ctx, in); !errors.Is(err, g.ErrTransport) {
		t.Fatal(err)
	}
	if _, err := c.Apply(ctx, in); err != g.ErrBlocked {
		t.Fatal(err)
	}
	d.FailNextObserve()
	if _, err := c.Observe(ctx); err == nil {
		t.Fatal("expected read failure")
	}
	d.Partial(true)
	o, err := c.Observe(ctx)
	if err != nil || o.Coverage.Runtime || o.Coverage.Declarations || mapping.Withdrawn(m, in.ExpectedRevision, o, true) {
		t.Fatal("partial observation", err)
	}
	d.Partial(false)
	o, err = c.Observe(ctx)
	if err != nil || len(o.Mappings) != 1 || o.Mappings[0].Endpoints[0].Category != "Shared" || !slices.Equal(d.Calls(), []string{"capabilities", "check", "apply", "observe", "observe", "observe"}) {
		t.Fatal(d.Calls(), err)
	}
	// Force a stale write as a device probe.
	var conflict *g.HTTPError
	if _, err := c.Apply(ctx, in); !errors.As(err, &conflict) || conflict.Status != 409 {
		t.Fatal(err)
	}
	if !d.Stop("a") {
		t.Fatal("missing declaration")
	}
	o, err = c.Observe(ctx)
	if err != nil || o.Mappings[0].Phase != "Stopped" || len(o.Mappings[0].Endpoints) != 0 {
		t.Fatal(o, err)
	}
	in.ExpectedRevision = *o.Revision
	if r, err := c.Apply(ctx, in); err != nil || r.Results[0].Outcome != "Unchanged" {
		t.Fatal(r, err)
	}
	del := g.ApplyRequest{ExpectedRevision: *o.Revision, Delete: []string{"a"}, Upsert: []g.Upsert{}}
	if r, err := c.Apply(ctx, del); err != nil || r.Results[0].Outcome != "Deleted" {
		t.Fatal(r, err)
	}
	o, err = c.Observe(ctx)
	if err != nil || !mapping.Withdrawn(m, del.ExpectedRevision, o, true) {
		t.Fatal(o, err)
	}
}

func TestFirstCompetition(t *testing.T) {
	a := g.Mapping{MappingID: "a", Interface: "wan", Mode: "DNAT", Family: "IPv4", Protocol: "TCP", AddressType: "Static", ExternalAddress: "10.1.0.1", ExternalPort: 8443, TargetAddress: "10.0.0.1", TargetPort: 443}
	for _, sameIngress := range []bool{true, false} {
		b := a
		b.MappingID = "b"
		if sameIngress {
			b.TargetPort++
		} else {
			b.ExternalPort++
		}
		for _, pair := range [][]g.Mapping{{a, b}, {b, a}} {
			d := New()
			apply := func(ms ...g.Mapping) g.Receipt {
				in := g.ApplyRequest{ExpectedRevision: *d.header().Revision, Delete: []string{}}
				for _, m := range ms {
					in.Upsert = append(in.Upsert, g.Upsert{Intent: "Create", Mapping: m})
				}
				return d.apply(in)
			}
			r := apply(pair...)
			if len(d.declarations) != 0 || *r.Revision != "10" || r.Results[0].Outcome != "Rejected" || r.Results[1].Outcome != "Rejected" {
				t.Fatal(r)
			}
			if apply(a).Results[0].Outcome != "Accepted" || apply(b).Results[0].Outcome != "Rejected" || len(d.declarations) != 1 {
				t.Fatal("lost existing owner")
			}
		}
	}
	d := New()
	d.Deny(444)
	b := a
	b.MappingID = "b"
	b.TargetPort = 444
	r := d.apply(g.ApplyRequest{ExpectedRevision: *d.header().Revision, Upsert: []g.Upsert{{Intent: "Create", Mapping: b}, {Intent: "Create", Mapping: a}}, Delete: []string{}})
	checkWinner(t, r, "LocalDenied")
}

func checkWinner(t *testing.T, r g.Receipt, reason string) {
	t.Helper()
	results := map[string]g.Result{}
	for _, row := range r.Results {
		results[row.MappingID] = row
	}
	b := results["b"]
	if len(r.Results) != 2 || results["a"].Outcome != "Accepted" || b.Outcome != "Rejected" || b.Reason == nil || *b.Reason != reason {
		t.Fatal("unexpected allocation", r)
	}
}

func TestLastSlot(t *testing.T) {
	create := func(id string, port uint16) g.Upsert {
		return g.Upsert{Intent: "Create", Mapping: g.Mapping{MappingID: id, Interface: "wan", Mode: "DNAT", Family: "IPv4", Protocol: "TCP", AddressType: "Static", ExternalAddress: "10.1.0.1", ExternalPort: port, TargetAddress: "10.0.0.1", TargetPort: port}}
	}
	a, b := create("a", 443), create("b", 444)
	for _, batch := range [][]g.Upsert{{b, a}, {a, b}} {
		d := New()
		var initial []g.Upsert
		for i := 0; i < maxMappings-1; i++ {
			initial = append(initial, create(fmt.Sprintf("old-%d", i), uint16(1000+i)))
		}
		d.apply(g.ApplyRequest{ExpectedRevision: "10", Upsert: initial, Delete: []string{}})
		r := d.apply(g.ApplyRequest{ExpectedRevision: *d.header().Revision, Upsert: batch, Delete: []string{}})
		if len(d.declarations) != maxMappings || d.declarations["a"].Mapping.MappingID != "a" {
			t.Fatal("wrong allocation", r)
		}
		checkWinner(t, r, "CapacityExceeded")
	}
}
