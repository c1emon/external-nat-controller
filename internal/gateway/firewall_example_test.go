package gateway_test

import (
	"errors"
	"slices"
	"testing"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Full belongs only to the scripted peer. No device capabilities are inferred.
func TestIPv6FirewallExamples(t *testing.T) {
	const vip = "2606:4700:ffff::40"
	tcp := g.Mapping{MappingID: "direct-tcp", Family: "IPv6", Interface: "wan", Mode: "Firewall",
		Protocol: "TCP", AddressType: "Direct", ExternalAddress: vip, ExternalPort: 443, TargetAddress: vip, TargetPort: 443}
	udp := tcp
	udp.MappingID, udp.Protocol = "direct-udp", "UDP"
	nat := tcp
	nat.MappingID, nat.Mode, nat.AddressType, nat.ExternalAddress, nat.ExternalPort = "dnat-tcp", "DNAT", "Static", "fd40::2", 8443
	natUDP := nat
	natUDP.Protocol = "UDP"

	for _, name := range []string{"ipv6-firewall", "ipv6-mode-switch"} {
		t.Run(name, func(t *testing.T) {
			switching := name == "ipv6-mode-switch"
			steps := load(t, name)
			wire := slices.DeleteFunc(slices.Clone(steps), func(s step) bool { return s.Event != "" })
			c := script(t, wire...)
			ctx := t.Context()
			cap := discover(t, c)
			// The switch peer offers UDP under DNAT only. Don't infer UDP Direct.
			if cap.Revision == nil || !cap.Supports(tcp) || cap.Supports(udp) == switching ||
				cap.Supports(nat) != switching || cap.Supports(natUDP) != switching {
				t.Fatal("expected exact mode and protocol profiles")
			}
			for _, p := range cap.Profiles {
				if len(p.MultipleExternalEntries) != 0 {
					t.Fatal("unexpected shared profile")
				}
			}
			rev := *cap.Revision
			observe := func(partial bool, want ...g.Mapping) g.Observation {
				t.Helper()
				o, err := c.Observe(ctx)
				if err != nil || o.Revision == nil || *o.Revision != rev || !o.Protection.Complete ||
					len(o.Risks) != 0 || len(o.Mappings) != len(want) || mapping.CompleteCoverage(o.Coverage) == partial {
					t.Fatal("unexpected observation", err)
				}
				for i, m := range want {
					d := o.Mappings[i]
					if d.Mapping != m || d.Phase != "Active" || len(d.Deviations) != 0 || len(d.Endpoints) != 1 {
						t.Fatal("unexpected declaration", m.MappingID)
					}
					ep := d.Endpoints[0]
					if ep.Address != m.ExternalAddress || ep.Commit.Result != "Succeeded" || ep.Runtime.Result != "Match" ||
						(m.Mode == "Firewall" && ep.Category != "GlobalUnicast") {
						t.Fatal("unexpected endpoint", m.MappingID)
					}
				}
				return o
			}
			create := func(ms ...g.Mapping) g.Observation {
				t.Helper()
				in := g.ApplyRequest{ExpectedRevision: rev, Delete: []string{}}
				candidates := slices.Clone(ms)
				if !switching {
					other := tcp
					other.MappingID, other.ExternalAddress, other.TargetAddress = "other-vip", "2606:4700:ffff::41", "2606:4700:ffff::41"
					candidates = append(candidates, other)
				}
				check, err := c.Check(ctx, g.CheckRequest{ExpectedRevision: rev, Candidates: candidates})
				if err != nil {
					t.Fatal(err)
				}
				for i, m := range ms {
					if check.Results[i].Decision != "Allow" {
						t.Fatal("candidate not allowed", m.MappingID)
					}
					in.Upsert = append(in.Upsert, g.Upsert{Intent: "Create", Mapping: m})
				}
				if !switching {
					if d := check.Results[len(ms)]; d.Decision != "Deny" || d.Reason == nil || *d.Reason != "LocalDenied" {
						t.Fatal("unauthorized VIP")
					}
				}
				r, err := c.Apply(ctx, in)
				if err != nil || r.Revision == nil || len(r.Risks) != 0 {
					t.Fatal("create", err)
				}
				rev = *r.Revision
				o := observe(false, ms...)
				for i, d := range o.Mappings {
					result := r.Results[i]
					if result.Outcome != "Accepted" || result.MappingVersion == nil || *result.MappingVersion != d.MappingVersion ||
						d.BaseRevision != in.ExpectedRevision {
						t.Fatal("create version mismatch", d.Mapping.MappingID)
					}
				}
				return o
			}
			remove := func(d g.Declaration, wait bool, survivors ...g.Mapping) g.Observation {
				t.Helper()
				base := rev
				r, err := c.Apply(ctx, g.ApplyRequest{ExpectedRevision: base, Upsert: []g.Upsert{}, Delete: []string{d.Mapping.MappingID}})
				if err != nil || r.Revision == nil || len(r.Risks) != 0 || r.Results[0].Outcome != "Deleted" ||
					r.Results[0].MappingVersion == nil || *r.Results[0].MappingVersion != d.MappingVersion {
					t.Fatal("delete", err)
				}
				rev = *r.Revision
				if wait && mapping.Withdrawn(d.Mapping, base, observe(true), true) {
					t.Fatal("partial coverage allowed a mode change")
				}
				o := observe(false, survivors...)
				if mapping.Withdrawn(d.Mapping, base, o, false) || !mapping.Withdrawn(d.Mapping, base, o, true) {
					t.Fatal("require complete observation and exclusion of outstanding writers")
				}
				return o
			}
			if !switching {
				bad := steps[1].InvalidCandidates
				if len(bad) != 8 {
					t.Fatal("missing local rejection cases")
				}
				for _, raw := range bad {
					m := decode[g.Mapping](t, raw, true)
					_, checkErr := c.Check(ctx, g.CheckRequest{ExpectedRevision: rev, Candidates: []g.Mapping{m}})
					_, applyErr := c.Apply(ctx, g.ApplyRequest{ExpectedRevision: rev, Upsert: []g.Upsert{{Intent: "Create", Mapping: m}}, Delete: []string{}})
					if !errors.Is(checkErr, g.ErrProtocol) || !errors.Is(applyErr, g.ErrProtocol) {
						t.Fatal("invalid candidate sent", m.MappingID)
					}
				}
				both := create(tcp, udp)
				left := remove(both.Mappings[1], false, tcp)
				if left.Mappings[0].MappingVersion != both.Mappings[0].MappingVersion ||
					left.Mappings[0].Endpoints[0].EndpointVersion != both.Mappings[0].Endpoints[0].EndpointVersion {
					t.Fatal("UDP withdrawal changed TCP")
				}
				remove(left.Mappings[0], false)
				return
			}
			before := observe(false, nat)
			remove(before.Mappings[0], true)
			direct := create(tcp)
			remove(direct.Mappings[0], true)
			q := g.Query{Family: "IPv6", Interface: "wan"}
			addresses, err := c.Interfaces(ctx, g.InterfaceRequest{Queries: []g.Query{q}})
			if err != nil || addresses.Revision == nil || *addresses.Revision != rev ||
				!slices.Equal(addresses.Interfaces[0].Addresses, []g.Address{{Address: nat.ExternalAddress, Category: "ULA", State: "Available"}}) {
				t.Fatal("DNAT address recheck", err)
			}
			again := create(nat)
			remove(again.Mappings[0], false)
		})
	}
}
