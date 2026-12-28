package gateway_test

import (
	"slices"
	"strings"
	"testing"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Exercise the v1 client against the shared transcript, independently of
// the controller's family selection and the plugin's PF implementation.
func TestStaticDualStackExample(t *testing.T) {
	c := script(t, load(t, "static-dual-stack")...)
	ctx := t.Context()
	cap := discover(t, c)
	if cap.Compatibility != "Full" || cap.Revision == nil || cap.Limits.MaxMappings < 4 || cap.Limits.MaxEndpoints < 4 || len(cap.Profiles) != 4 {
		t.Fatal("expected four enabled single-entry profiles")
	}
	for _, p := range cap.Profiles {
		if len(p.MultipleExternalEntries) != 0 {
			t.Fatal("sharing is not required")
		}
	}
	rev := *cap.Revision
	v4 := g.Query{Interface: "wan", Family: "IPv4"}
	v6 := g.Query{Interface: "wan", Family: "IPv6"}
	addresses := map[g.Query]g.Address{
		v4: {Address: "10.40.0.2", Category: "Private", State: "Available"},
		v6: {Address: "fd40::2", Category: "ULA", State: "Available"},
	}
	// The combined reply deliberately reverses the order of the queries.
	for _, queries := range [][]g.Query{{v4, v6}, {v6}} {
		out, err := c.Interfaces(ctx, g.InterfaceRequest{Queries: queries})
		if err != nil || out.Revision == nil || *out.Revision != rev || len(out.Interfaces) != len(queries) {
			t.Fatal("interface discovery", err)
		}
		for _, s := range out.Interfaces {
			if s.Query == v6 && len(queries) == 2 {
				if s.State != "Unknown" || len(s.Addresses) != 0 || !slices.Contains(s.Reasons, "ObservationFailed") {
					t.Fatal("missing partial observation failure")
				}
			} else if s.State != "Ready" || !slices.Equal(s.Addresses, []g.Address{addresses[s.Query]}) {
				t.Fatal("unexpected address", s.Query)
			}
		}
	}
	pair := func(q g.Query, prefix, vip string) []g.Mapping {
		var ms []g.Mapping
		for _, proto := range []string{"TCP", "UDP"} {
			m := g.Mapping{MappingID: prefix + strings.ToLower(proto), Interface: q.Interface, Family: q.Family,
				Mode: "DNAT", Protocol: proto, AddressType: "Static", ExternalAddress: addresses[q].Address,
				ExternalPort: 56301, TargetAddress: vip, TargetPort: 56301}
			if !cap.Supports(m) {
				t.Fatal("missing profile", m.MappingID)
			}
			ms = append(ms, m)
		}
		return ms
	}
	ipv4, ipv6 := pair(v4, "m4-", "10.92.0.40"), pair(v6, "m6-", "fd92::40")
	live := map[string]mapping.Intent{}
	first := map[string]g.Declaration{}
	retired := map[string]g.Declaration{}
	apply := func(create bool, ms []g.Mapping) {
		t.Helper()
		in := g.ApplyRequest{ExpectedRevision: rev, Upsert: []g.Upsert{}, Delete: []string{}}
		if create {
			check, err := c.Check(ctx, g.CheckRequest{ExpectedRevision: rev, Candidates: ms})
			if err != nil {
				t.Fatal(err)
			}
			for i, m := range ms {
				if check.Results[i].Decision != "Allow" {
					t.Fatal("expected allowed candidate", m.MappingID)
				}
				in.Upsert = append(in.Upsert, g.Upsert{Intent: "Create", Mapping: m})
			}
		} else {
			for _, m := range ms {
				in.Delete = append(in.Delete, m.MappingID)
			}
		}
		r, err := c.Apply(ctx, in)
		if err != nil || len(r.Risks) != 0 || r.Revision == nil || g.Compare(*r.Revision, rev) <= 0 {
			t.Fatal("apply", err)
		}
		for i, m := range ms {
			id, result := m.MappingID, r.Results[i]
			if result.MappingVersion == nil || result.MappingID != id {
				t.Fatal("unversioned or mismatched receipt", id)
			}
			if create {
				if result.Outcome != "Accepted" {
					t.Fatal("not accepted", id)
				}
				live[id] = mapping.Intent{Mapping: m, BaseRevision: rev, MappingVersion: *result.MappingVersion}
			} else {
				if result.Outcome != "Deleted" || live[id].MappingVersion != *result.MappingVersion || !slices.Contains(result.Effects, "WithdrawalVerified") {
					t.Fatal("unconfirmed deletion", id)
				}
				delete(live, id)
				retired[id] = first[id]
				delete(first, id)
			}
		}
		rev = *r.Revision
		o, err := c.Observe(ctx)
		if err != nil || o.Revision == nil || *o.Revision != rev || !mapping.CompleteCoverage(o.Coverage) || !o.Protection.Complete || len(o.Risks) != 0 || len(o.Mappings) != len(live) {
			t.Fatal("incomplete observation", err)
		}
		for _, d := range o.Mappings {
			id := d.Mapping.MappingID
			want := live[id]
			if d.Mapping != want.Mapping || d.BaseRevision != want.BaseRevision || d.MappingVersion != want.MappingVersion ||
				d.Phase != "Active" || len(d.Deviations) != 0 || len(d.Endpoints) != 1 {
				t.Fatal("unexpected declaration", id)
			}
			ep := d.Endpoints[0]
			addr := addresses[g.Query{Interface: d.Mapping.Interface, Family: d.Mapping.Family}]
			if ep.Address != addr.Address || ep.Category != addr.Category || ep.Runtime.Result != "Match" || ep.Runtime.CheckedAt == nil ||
				ep.Commit.Result != "Succeeded" || ep.Commit.AppliedAt == nil {
				t.Fatal("unexpected endpoint", id)
			}
			if old, ok := first[id]; ok {
				before := old.Endpoints[0]
				if before.EndpointVersion != ep.EndpointVersion || !before.Commit.AppliedAt.Equal(*ep.Commit.AppliedAt) {
					t.Fatal("survivor changed", id)
				}
				continue
			}
			if old, ok := retired[id]; ok && (g.Compare(d.MappingVersion, old.MappingVersion) <= 0 ||
				g.Compare(ep.EndpointVersion, old.Endpoints[0].EndpointVersion) <= 0) {
				t.Fatal("recreated mapping reused an earlier version", id)
			}
			first[id] = d
		}
	}
	apply(true, slices.Concat(ipv4, ipv6))
	apply(false, ipv6)
	apply(true, ipv6)
	apply(false, ipv4)
	apply(false, ipv6)
}
