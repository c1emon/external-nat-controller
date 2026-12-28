package gateway_test

import (
	"slices"
	"testing"
	"time"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Events describe the scripted peer's conditions. No clock or device runs here.
func TestDynamicExamples(t *testing.T) {
	for _, name := range []string{"dynamic-follow", "dynamic-ipv4-ambiguity"} {
		t.Run(name, func(t *testing.T) {
			v6 := name == "dynamic-follow"
			steps := load(t, name)
			m := g.Mapping{MappingID: "m-v4", Family: "IPv4", Interface: "wan", Mode: "DNAT",
				Protocol: "TCP", AddressType: "Dynamic", ExternalPort: 8443, TargetAddress: "10.92.0.40", TargetPort: 443}
			a, category := "10.40.0.2", "Private"
			if v6 {
				m.MappingID, m.Family, m.TargetAddress = "m-v6", "IPv6", "2001:db8:1::10"
				a, category = "2001:db8:2::1", "GlobalUnicast"
			}
			// Each event changes the conditions of exactly the following observation.
			var calls []step
			var events []string
			event := ""
			for _, s := range steps {
				if s.Event != "" {
					if event != "" {
						t.Fatal("event without observation", event)
					}
					event = s.Event
					continue
				}
				if s.Request.Path == "observe" {
					events = append(events, event)
					event = ""
				}
				calls = append(calls, s)
			}
			expected := []string{"", "ambiguous", "unique", "stable"}
			if v6 {
				expected = []string{"", "offline", "capacity", "lost", "return"}
			}
			if event != "" || !slices.Equal(events, expected) {
				t.Fatal("unexpected dynamic events", events, event)
			}
			c := script(t, calls...)
			ctx := t.Context()
			cap := discover(t, c)
			if cap.Revision == nil || !cap.Supports(m) {
				t.Fatal("missing dynamic profile")
			}
			if v6 && (cap.Limits.MaxEndpoints != 1 || len(cap.Profiles) != 1 ||
				!slices.Contains(cap.Profiles[0].MultipleExternalEntries, "Addresses")) {
				t.Fatal("expected IPv6 address sharing with one initial slot")
			}
			// IPv4 starts with an existing declaration. IPv6 starts with no address.
			want := mapping.Intent{Mapping: m, BaseRevision: "10", MappingVersion: "11"}
			if v6 {
				want.BaseRevision = *cap.Revision
				check, err := c.Check(ctx, g.CheckRequest{ExpectedRevision: want.BaseRevision, Candidates: []g.Mapping{m}})
				if err != nil || len(check.Results) != 1 || check.Results[0].Decision != "Allow" {
					t.Fatal("check", err)
				}
				r, err := c.Apply(ctx, g.ApplyRequest{ExpectedRevision: want.BaseRevision,
					Upsert: []g.Upsert{{Intent: "Create", Mapping: m}}, Delete: []string{}})
				if err != nil || len(r.Results) != 1 || len(r.Risks) != 0 {
					t.Fatal("apply", err)
				}
				result := r.Results[0]
				if result.Outcome != "Accepted" || result.MappingVersion == nil || result.Reason == nil || *result.Reason != "WaitingForAddress" {
					t.Fatal("expected acceptance without an address")
				}
				want.MappingVersion = *result.MappingVersion
			}

			observe := func(reason string, waiting []g.Waiting, addresses ...string) map[string]g.Endpoint {
				t.Helper()
				o, err := c.Observe(ctx)
				if err != nil || o.Revision == nil || !mapping.CompleteCoverage(o.Coverage) || !o.Protection.Complete ||
					len(o.Risks) != 0 || len(o.Mappings) != 1 {
					t.Fatal("incomplete observation", err)
				}
				d := o.Mappings[0]
				if d.Mapping != want.Mapping || d.MappingVersion != want.MappingVersion || d.BaseRevision != want.BaseRevision ||
					d.Phase != "Active" || len(d.Deviations) != 0 {
					t.Fatal("dynamic declaration changed")
				}
				var reasons []string
				if reason != "" {
					reasons = []string{reason}
				}
				if !slices.Equal(d.Reasons, reasons) || !slices.Equal(d.Waiting, waiting) || len(d.Endpoints) != len(addresses) {
					t.Fatal("unexpected dynamic state")
				}
				live := map[string]g.Endpoint{}
				for _, ep := range d.Endpoints {
					_, duplicate := live[ep.Address]
					if duplicate || !slices.Contains(addresses, ep.Address) || ep.Category != category ||
						ep.Commit.Result != "Succeeded" || ep.Commit.AppliedAt == nil || ep.Runtime.Result != "Match" || len(ep.Reasons) != 0 {
						t.Fatal("unexpected endpoint")
					}
					live[ep.Address] = ep
				}
				return live
			}
			var first, last g.Endpoint
			if v6 {
				const b = "2001:db8:2::2"
				observe("WaitingForAddress", nil)
				first = observe("", []g.Waiting{{Address: b, Reason: "CapacityExceeded"}}, a)[a]
				both := observe("", nil, a, b)
				onlyB := observe("", nil, b)
				back := observe("", nil, a, b)
				last = back[a]
				// Only this script uses B's runtime check to mark the loss of A.
				if !both[a].Runtime.CheckedAt.After(*first.Runtime.CheckedAt) ||
					last.Commit.AppliedAt.Sub(*onlyB[b].Runtime.CheckedAt) != time.Second {
					t.Fatal("expected a fresh check after redial and same-address recovery one second after withdrawal")
				}
				for _, pair := range [][2]g.Endpoint{{first, both[a]}, {both[b], onlyB[b]}, {onlyB[b], back[b]}} {
					if pair[0].EndpointVersion != pair[1].EndpointVersion || !pair[0].Commit.AppliedAt.Equal(*pair[1].Commit.AppliedAt) {
						t.Fatal("surviving endpoint changed")
					}
				}
			} else {
				first = observe("", nil, a)[a]
				observe("AddressAmbiguous", nil)
				observe("Stabilizing", nil)
				last = observe("", nil, a)[a]
			}
			if g.Compare(last.EndpointVersion, first.EndpointVersion) <= 0 || !last.Commit.AppliedAt.After(*first.Commit.AppliedAt) {
				t.Fatal("reopened endpoint did not receive a new version and commit time")
			}
		})
	}
}
