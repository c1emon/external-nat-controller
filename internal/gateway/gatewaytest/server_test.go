package gatewaytest

import (
	"errors"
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
