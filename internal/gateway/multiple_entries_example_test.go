package gateway_test

import (
	"reflect"
	"slices"
	"testing"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// The scripted peer is a device probe. Conflicting candidates in the fixtures
// exercise the wire contract, independently of business arbitration.
func TestStaticMultipleEntriesExamples(t *testing.T) {
	profile := func(family, protocol string, flags []string) g.Profile {
		return g.Profile{Family: family, Mode: "DNAT", Protocol: protocol, AddressType: "Static", MultipleExternalEntries: flags}
	}
	for _, name := range []string{"static-multiple-entries", "static-sharing-profiles"} {
		t.Run(name, func(t *testing.T) {
			steps := load(t, name)
			c := script(t, steps...)
			ctx := t.Context()
			cap := discover(t, c)
			combined := name == "static-multiple-entries"
			profiles := []g.Profile{profile("IPv4", "TCP", []string{"Combined"})}
			if !combined {
				profiles = []g.Profile{profile("IPv4", "TCP", []string{"Addresses"}), profile("IPv4", "UDP", []string{"Ports"}),
					profile("IPv6", "TCP", []string{"Addresses", "Ports"}), profile("IPv6", "UDP", []string{})}
			}
			if cap.Revision == nil || cap.Compatibility != "Full" || !reflect.DeepEqual(cap.Profiles, profiles) ||
				combined && (cap.Limits.MaxMappings != 4 || cap.Limits.MaxEndpoints != 3) {
				t.Fatal("unexpected profiles or limits")
			}
			rev := *cap.Revision
			live := map[string]g.Declaration{}
			create := func(index int, ids ...string) {
				t.Helper()
				ms := decode[g.CheckRequest](t, steps[index].Request.Body, true).Candidates
				check, err := c.Check(ctx, g.CheckRequest{ExpectedRevision: rev, Candidates: ms})
				if err != nil || len(ms) != len(ids) {
					t.Fatal("check", err)
				}
				in := g.ApplyRequest{ExpectedRevision: rev, Delete: []string{}}
				for i, m := range ms {
					d := check.Results[i]
					if !cap.Supports(m) || m.MappingID != ids[i] || d.MappingID != ids[i] || d.Decision != "Allow" {
						t.Fatal("unexpected candidate or decision", ids[i])
					}
					in.Upsert = append(in.Upsert, g.Upsert{Intent: "Create", Mapping: m})
				}
				r, err := c.Apply(ctx, in)
				if err != nil || r.Revision == nil || len(r.Risks) != 0 {
					t.Fatal("create", err)
				}
				for i, id := range ids {
					result := r.Results[i]
					outcome, reason := "Accepted", ""
					switch id {
					case "m-0", "m-1", "a-3", "s-3":
						outcome, reason = "Rejected", "EntryConflict"
					case "m-e":
						outcome, reason = "Rejected", "CapacityExceeded"
					case "m-d":
						reason = "CapacityExceeded"
					}
					if result.MappingID != id || result.Outcome != outcome || (reason == "") != (result.Reason == nil) ||
						result.Reason != nil && *result.Reason != reason {
						t.Fatal("misassociated receipt", id)
					}
					if outcome == "Rejected" {
						if result.MappingVersion != nil || len(result.Effects) != 0 {
							t.Fatal("rejected new mapping acquired state", id)
						}
						continue
					}
					if result.MappingVersion == nil || !slices.Contains(result.Effects, "MappingSaved") ||
						slices.Contains(result.Effects, "OpeningStarted") != (reason == "") {
						t.Fatal("incorrect acceptance or attempt", id)
					}
					live[id] = g.Declaration{Mapping: ms[i], BaseRevision: rev, MappingVersion: *result.MappingVersion}
				}
				rev = *r.Revision
			}
			remove := func(ids ...string) {
				t.Helper()
				r, err := c.Apply(ctx, g.ApplyRequest{ExpectedRevision: rev, Upsert: []g.Upsert{}, Delete: ids})
				if err != nil || r.Revision == nil || len(r.Risks) != 0 {
					t.Fatal("delete", err)
				}
				for i, id := range ids {
					result := r.Results[i]
					if result.MappingID != id || result.Outcome != "Deleted" || result.MappingVersion == nil ||
						*result.MappingVersion != live[id].MappingVersion || !slices.Contains(result.Effects, "WithdrawalVerified") {
						t.Fatal("withdrawal", id)
					}
					delete(live, id)
				}
				rev = *r.Revision
			}
			observe := func(waiting string) {
				t.Helper()
				o, err := c.Observe(ctx)
				if err != nil || o.Revision == nil || g.Compare(*o.Revision, rev) < 0 || !mapping.CompleteCoverage(o.Coverage) ||
					!o.Protection.Complete || len(o.Risks) != 0 || len(o.Mappings) != len(live) {
					t.Fatal("incomplete observation", err)
				}
				for _, d := range o.Mappings {
					id := d.Mapping.MappingID
					old := live[id]
					if d.Mapping != old.Mapping || d.BaseRevision != old.BaseRevision || d.MappingVersion != old.MappingVersion ||
						d.Phase != "Active" || len(d.Deviations) != 0 {
						t.Fatal("declaration changed", id)
					}
					if id == waiting {
						want := g.Waiting{Address: d.Mapping.ExternalAddress, Reason: "CapacityExceeded"}
						if len(d.Endpoints) != 0 || !slices.Equal(d.Waiting, []g.Waiting{want}) || !slices.Contains(d.Reasons, want.Reason) {
							t.Fatal("expected unattempted address", id)
						}
					} else {
						if len(d.Waiting) != 0 || len(d.Endpoints) != 1 || len(d.Reasons) != 0 {
							t.Fatal("expected one endpoint", id)
						}
						ep := d.Endpoints[0]
						if ep.Address != d.Mapping.ExternalAddress || ep.Commit.Result != "Succeeded" || ep.Runtime.Result != "Match" ||
							len(old.Waiting) != 0 && g.Compare(ep.EndpointVersion, rev) <= 0 {
							t.Fatal("incorrect attempt", id)
						}
						if len(old.Endpoints) != 0 && (old.Endpoints[0].EndpointVersion != ep.EndpointVersion ||
							!old.Endpoints[0].Commit.AppliedAt.Equal(*ep.Commit.AppliedAt)) {
							t.Fatal("surviving endpoint changed", id)
						}
					}
					live[id] = d
				}
				rev = *o.Revision
			}
			if combined {
				create(1, "m-e", "m-d", "m-c", "m-b", "m-a", "m-1", "m-0")
				observe("m-d")
				remove("m-c")
				observe("") // Independent recalculation, without a second Create for m-d.
				remove("m-d")
				observe("")
				remove("m-a", "m-b")
			} else {
				create(1, "a-1", "a-2", "p-1", "p-2", "s-1", "s-2")
				observe("")
				create(4, "s-3", "a-3")
				observe("")
				remove("a-2", "p-2")
				observe("")
				remove("a-1", "p-1", "s-1", "s-2")
			}
			observe("")
		})
	}
}

func TestStaticWaitingBoundToAddress(t *testing.T) {
	steps := load(t, "static-multiple-entries")
	o := decode[g.Observation](t, steps[3].Response.Body, false)
	for i := range o.Mappings {
		d := &o.Mappings[i]
		if d.Mapping.MappingID != "m-d" || len(d.Waiting) != 1 {
			continue
		}
		d.Waiting[0].Address = "10.40.0.2"
		if o.Valid() {
			t.Fatal("accepted another static address")
		}
		d.Mapping.Family, d.Mapping.ExternalAddress, d.Mapping.TargetAddress = "IPv6", "fd40::3", "fd92::40"
		d.Waiting[0].Address = "fd40:0:0:0:0:0:0:3"
		if !o.Valid() {
			t.Fatal("equivalent IPv6 address rejected")
		}
		return
	}
	t.Fatal("missing waiting declaration")
}
