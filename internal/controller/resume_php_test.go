//go:build integration && m4a2

package controller

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestResumePHP exercises the actual action, HTTPS client and PHP dispatcher.
// A withdrawn declaration leaves its device incident behind in SQLite.
func TestResumePHP(t *testing.T) {
	peer, fixture := dualPHP(t, "")
	cfg, auth := gatewaytest.TLS(t, peer)
	ctx := t.Context()
	c, err := gateway.New(cfg, auth)
	must(t, err)
	t.Cleanup(c.Close)
	cap, err := c.Capabilities(ctx)
	must(t, err)
	if cap.Revision == nil {
		t.Fatal("missing fixture revision")
	}
	m := gateway.Mapping{MappingID: "m4", Family: "IPv4", Protocol: "TCP", Interface: "wan", Mode: "DNAT", AddressType: "Static",
		ExternalAddress: "10.40.0.2", ExternalPort: 56301, TargetAddress: "10.92.0.40", TargetPort: 56301}
	create, err := c.Apply(ctx, gateway.ApplyRequest{ExpectedRevision: *cap.Revision, Upsert: []gateway.Upsert{{Intent: "Create", Mapping: m}}, Delete: []string{}})
	must(t, err)
	if len(create.Results) != 1 || create.Results[0].Outcome != "Accepted" {
		t.Fatal("fixture declaration not accepted")
	}
	fixture("portViolation")
	o, err := c.Observe(ctx)
	fixture("")
	must(t, err)
	if o.Revision == nil || len(o.Protection.Incidents) != 1 || o.Protection.Incidents[0].Reason != "PortViolation" {
		t.Fatal("missing device incident")
	}
	event := o.Protection.Incidents[0].EventID
	del, err := c.Apply(ctx, gateway.ApplyRequest{ExpectedRevision: *o.Revision, Upsert: []gateway.Upsert{}, Delete: []string{m.MappingID}})
	must(t, err)
	if len(del.Results) != 1 || del.Results[0].Outcome != "Deleted" || del.Revision == nil {
		t.Fatal("fixture declaration not withdrawn")
	}

	e, g := emptyDeviceWithPeer(t, "Independent", cfg, auth)
	drive(t, e, g)
	if !g.Status.Paused || len(g.Status.Incidents) != 1 || g.Status.Incidents[0].EventID != event {
		t.Fatal("device pause not recorded")
	}
	x := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "resume"}, Spec: api.NATGatewayActionSpec{Action: "Resume", Gateway: "edge", IncidentID: api.ActionID(g.Status.Incidents[0].ID)}}
	must(t, e.Client.Create(ctx, x))
	drive(t, e, g)
	s, err := c.Status(ctx)
	must(t, err)
	if !g.Status.Paused || s.Revision == nil || gateway.Compare(*s.Revision, *del.Revision) <= 0 || !gatewayProtectionActive(s.Protection) {
		t.Fatal("expected resolved device event and pending controller verification")
	}
	drive(t, e, g)
	drive(t, e, g)
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(x), x))
	if g.Status.Paused || len(g.Status.Incidents) != 0 || x.Status.Result != "Succeeded" || x.Status.Reason != "Resumed" {
		t.Fatal("resume not confirmed", x.Status.Phase, x.Status.Reason)
	}
}
