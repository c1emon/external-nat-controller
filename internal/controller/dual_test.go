package controller

import (
	"context"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func dualSlots() mapping.Request {
	_, r, _ := existingMapping()
	r.Policy.Families = []api.Family{"IPv4", "IPv6"}
	r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"TCP", "UDP"}
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = []api.Name{"10.40.0.2"}
	r.Gateway.Spec.ExternalIPGroups = append(r.Gateway.Spec.ExternalIPGroups, api.ExternalIPGroup{Name: "six", Family: "IPv6", Addresses: []api.Name{"fd40::2"}})
	r.Gateway.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{CIDRs: []api.Name{"fd92::/64"}, Mode: "DNAT"}}}
	r.Gateway.Status.ExternalIPGroups = append(r.Gateway.Status.ExternalIPGroups, api.GroupIdentity{Name: "six", GroupID: "2"})
	r.Service.Spec.Ports = []core.ServicePort{{Port: 56301, Protocol: "TCP"}, {Port: 56301, Protocol: "UDP"}}
	r.Service.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "10.92.0.40"}, {IP: "fd92::40"}}
	class := mapping.IncusClass
	r.Service.Spec.LoadBalancerClass = &class
	port := intstr.FromInt(56301)
	r.App.Spec.Mappings = []api.MappingGroup{{ServicePorts: &port}}
	r.Resolve()
	return r
}

type familyReader struct {
	g.Header
	g.Protection
	profiles         []g.Profile
	unknown, changed string
	calls            map[string]int
}

func (r *familyReader) Capabilities(context.Context) (g.Capabilities, error) {
	return g.Capabilities{Header: r.Header, Compatibility: "Full", Permissions: []string{"Read", "Write"}, Profiles: r.profiles, Limits: g.Limits{MaxBatch: 1, MaxRequestBytes: 4096}}, nil
}
func (r *familyReader) Status(context.Context) (g.Status, error) {
	return g.Status{Header: r.Header, Health: "Ready", Protection: r.Protection}, nil
}
func (r *familyReader) Observe(context.Context) (g.Observation, error) {
	return g.Observation{Header: r.Header, Protection: r.Protection, Coverage: g.Coverage{Declarations: true, Runtime: true, Risks: true}}, nil
}
func (r *familyReader) Interfaces(_ context.Context, req g.InterfaceRequest) (g.Interfaces, error) {
	if req.Queries != nil {
		return g.Interfaces{}, g.ErrProtocol
	}
	r.calls["enumerate"]++
	out := g.Interfaces{Header: r.Header}
	for _, p := range r.profiles {
		if r.calls[p.Family] == r.calls["enumerate"] {
			continue
		}
		r.calls[p.Family]++
		q := g.Query{Interface: "wan", Family: p.Family}
		addr := "10.40.0.2"
		if q.Family == "IPv6" {
			addr = "FD40:0::2"
		}
		s := g.Snapshot{Query: q, State: "Ready", Addresses: []g.Address{{Address: addr, State: "Available"}}}
		if q.Family == r.unknown {
			s.State = "Unknown"
		}
		out.Interfaces = append(out.Interfaces, s)
	}
	if r.changed != "" {
		rev := "11"
		out.Revision = &rev
	}
	return out, nil
}
func (r *familyReader) Check(_ context.Context, req g.CheckRequest) (g.Checks, error) {
	if len(req.Candidates) != 1 || req.ExpectedRevision != *r.Revision {
		return g.Checks{}, g.ErrProtocol
	}
	return g.Checks{Header: r.Header, Results: []g.Decision{{MappingID: req.Candidates[0].MappingID, Decision: "Allow"}}}, nil
}

func TestFamilyProbe(t *testing.T) {
	req := dualSlots()
	for _, tc := range []string{"all", "IPv6-only", "one unsupported", "unknown", "revision changed"} {
		t.Run(tc, func(t *testing.T) {
			rev, no := "10", false
			r := &familyReader{Header: g.Header{APIVersion: "v1", Revision: &rev}, Protection: g.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no}, calls: map[string]int{}}
			for _, ch := range req.Choices {
				if tc == "IPv6-only" && ch.Family == "IPv4" || tc == "one unsupported" && ch.Family == "IPv6" && ch.Protocol == "UDP" {
					continue
				}
				r.profiles = append(r.profiles, g.Profile{Family: ch.Family, Protocol: ch.Protocol, Mode: "DNAT", AddressType: "Static"})
			}
			if tc == "unknown" {
				r.unknown = "IPv6"
			}
			if tc == "revision changed" {
				r.changed = "IPv6"
			}
			in := mapping.Input{Gateway: req.Gateway, Requests: []mapping.Request{req}, Current: true}
			in.Facts = probe(t.Context(), r, in.Requests)
			if r.calls["IPv6"] != 1 || r.calls["IPv4"] != 1 && tc != "IPv6-only" || tc == "IPv6-only" && r.calls["IPv4"] != 0 {
				t.Fatal("queries", r.calls)
			}
			if tc == "revision changed" {
				if !in.Facts.InvalidatedRead || len(in.Facts.Decisions) != 0 {
					t.Fatal("mixed revisions")
				}
				return
			}
			if in.Facts.Reason != "" {
				t.Fatal("family disabled a healthy neighbour", in.Facts.Reason)
			}
			plans := in.Plans()
			s := mapping.Public(req, plans)
			for i, ch := range req.Choices {
				m := ch.Options[0].Mapping
				want := "PendingProtection"
				if !in.Facts.Capabilities.Supports(m) {
					want = "UnsupportedProfile"
				} else if m.Family == r.unknown {
					want = "Unknown"
				}
				d := s.Decisions[i]
				if d.Family != m.Family || d.Protocol != m.Protocol || d.Reason != want || (in.Facts.Decisions[m.MappingID] == "Allow") != (want == "PendingProtection") {
					t.Fatal("wrong profile decision", d)
				}
			}
		})
	}
}

func TestDualStackJournalAndClaim(t *testing.T) {
	q := dualSlots()
	q.App.Name = "app"
	rec := newRecord("default", q.App, q.Gateway)
	rec.UID = "record"
	rec.secret.UID = "record"
	rec.secret.ResourceVersion = "1"
	names := map[string]bool{}
	for _, ch := range q.Choices {
		v := &responsibility{Candidate: ch.Options[0], Service: target(q.App), Generation: 1, Policy: "1", Requester: "consumer", Intent: "Reserve", RequestID: "request"}
		v.Reservation = "Cooperative"
		name := endpointName(v.Candidate)
		if !v.claimSpec().validTarget() || names[name] {
			t.Fatal("claim identity", ch.Family, ch.Protocol)
		}
		names[name] = true
		rec.Entries[v.Mapping.MappingID] = v
		v.register(&operation{ID: "create", Kind: "Create", Expected: "5", Term: "term", Round: "one", Pending: true})
		if ch.Family == "IPv6" {
			v.Cleaning = true
			v.register(&operation{ID: "delete", Kind: "Delete", Expected: "6", Term: "term", Round: "two", Pending: true})
			alias := "FD92:0::40"
			d := g.Deviation{TargetAddress: &alias, Protocol: &v.Mapping.Protocol, TargetPort: &v.Mapping.TargetPort, Withdrawal: "Pending"}
			if deviationTarget(d) != name {
				t.Fatal("equivalent risk escaped claim")
			}
			for _, ip := range []string{alias, "fd92::40%wan", "::ffff:10.92.0.40"} {
				spec := v.claimSpec()
				spec.VIP = ip
				if spec.validTarget() {
					t.Fatal("noncanonical claim accepted")
				}
			}
		}
	}
	var err error
	rec.secret.Data, err = encode(rec.journal)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := decode(rec.secret)
	if err != nil || len(restored.Entries) != 4 {
		t.Fatal("recovery failed", err)
	}
	for id, v := range restored.Entries {
		if !v.claimSpec().validTarget() || !names[endpointName(v.Candidate)] || v.Mapping.MappingID != id || v.Cleaning != (v.Mapping.Family == "IPv6") || !v.Op.Pending || v.Cleaning && (v.Op.Kind != "Delete" || v.CreateOp == nil || !v.CreateOp.Pending) {
			t.Fatal("lost family ownership or pending write")
		}
	}
}

func TestIPv6ReferenceScope(t *testing.T) {
	r := dualSlots()
	r.App.Spec.Mappings[0].Families = []api.Family{"IPv6"}
	has := func(move bool) bool {
		return r.References(move, map[api.GroupName]bool{"six": true})
	}
	if !has(false) {
		t.Fatal("resolved DNAT group unprotected")
	}
	r.Service.Status.LoadBalancer.Ingress = r.Service.Status.LoadBalancer.Ingress[:1]
	if has(false) || !has(true) {
		t.Fatal("unknown target should protect gateway only")
	}
}

func TestDualExplicitReferencesWithoutService(t *testing.T) {
	r := dualSlots()
	g := &r.App.Spec.Mappings[0]
	g.IPs = []api.Name{"fd92::40", "10.92.0.40"}
	r.Service = nil
	has := func(group api.GroupName) bool {
		return r.References(false, map[api.GroupName]bool{group: true})
	}
	if !has("six") || !has("public") {
		t.Fatal("missing Service lost an explicit DNAT group reference")
	}
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"fd92::/64"}
	if !has("six") || has("public") {
		t.Fatal("each group requires authorization for its own VIP")
	}
	r.Gateway.Spec.IPv6.Rules[0].Mode = "Firewall"
	if has("six") {
		t.Fatal("Firewall target must not reserve a DNAT group")
	}
}
