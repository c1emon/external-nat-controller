package controller

import (
	"context"
	"reflect"
	"testing"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

type snapshotReader struct {
	familyReader
	v6 g.Snapshot
}

func (r *snapshotReader) Interfaces(ctx context.Context, req g.InterfaceRequest) (g.Interfaces, error) {
	out, err := r.familyReader.Interfaces(ctx, req)
	for i, snapshot := range out.Interfaces {
		if snapshot.Family == "IPv6" {
			out.Interfaces[i] = r.v6
		}
	}
	return out, err
}

func TestStaticInterfaceDiagnostics(t *testing.T) {
	req := dualSlots()
	q := g.Query{Interface: "wan", Family: "IPv6"}
	available := g.Address{Address: "FD40:0::2", Category: "ULA", State: "Available"}
	for _, tc := range []struct {
		state, reason, want string
		addresses           []g.Address
	}{
		{"Unknown", "ObservationFailed", "Unknown", []g.Address{available}},
		{"NotReady", "LinkDown", "InterfaceNotReady", nil},
		{"Ready", "AddressStabilizing", "StaticAddressUnavailable", []g.Address{
			{Address: "fd40::3", Category: "ULA", State: "Available"},
			{Address: "fd40::2", Category: "ULA", State: "Stabilizing"},
		}},
	} {
		t.Run(tc.state, func(t *testing.T) {
			rev, no := "10", false
			r := &snapshotReader{
				familyReader: familyReader{Header: g.Header{Revision: &rev}, Protection: g.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no}, calls: map[string]int{}},
				v6:           g.Snapshot{Query: q, State: tc.state, Reasons: []string{tc.reason}, Addresses: tc.addresses},
			}
			for _, ch := range req.Choices {
				r.profiles = append(r.profiles, g.Profile{Family: ch.Family, Protocol: ch.Protocol, Mode: "DNAT", AddressType: "Static"})
			}
			in := mapping.Input{Gateway: req.Gateway, Current: true, Requests: []mapping.Request{req}}
			f := probe(t.Context(), r, in.Requests)
			if f.Reason != "" || len(f.Decisions) != 2 || len(f.Interfaces) != 2 || !reflect.DeepEqual(f.Interfaces[q], r.v6) {
				t.Fatal("lost interface facts or checked an unavailable address")
			}
			in.Facts = f
			plans := in.Plans()
			status := mapping.Public(req, plans)
			for i, d := range status.Decisions {
				p := plans[i]
				if d.Family == "IPv4" {
					if p.Action != mapping.Add || f.Decisions[p.Mapping.MappingID] != "Allow" {
						t.Fatal("IPv4 blocked")
					}
				} else if d.Reason != tc.want || p.Action != mapping.Wait || p.Selected {
					t.Fatal("wrong static diagnosis", d.Reason)
				}
			}
			r.changed = "IPv6"
			if f := probe(t.Context(), r, in.Requests); !f.InvalidatedRead || len(f.Interfaces) != 0 || len(f.Decisions) != 0 {
				t.Fatal("published a partial interface view across revisions")
			}
		})
	}
}

type failedEnumeration struct {
	*familyReader
	err error
}

func (r failedEnumeration) Interfaces(context.Context, g.InterfaceRequest) (g.Interfaces, error) {
	return g.Interfaces{}, r.err
}

func TestInterfaceErrorRevisionFence(t *testing.T) {
	rev, advanced, no := "101", "102", false
	reader := &familyReader{
		Header:     g.Header{APIVersion: "v1", Revision: &rev},
		Protection: g.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no},
	}
	for _, tc := range []struct {
		name       string
		err        *g.HTTPError
		invalidate bool
	}{
		{"advanced", &g.HTTPError{Status: 503, Code: "Unavailable", Revision: &advanced}, true},
		{"conflict", &g.HTTPError{Status: 409}, true},
		{"same", &g.HTTPError{Status: 503, Code: "Unavailable", Revision: &rev}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := probe(t.Context(), failedEnumeration{reader, tc.err}, nil)
			if !f.Failed || f.InvalidatedRead != tc.invalidate || (f.Revision == "") != tc.invalidate ||
				f.Observation.Revision == nil || *f.Observation.Revision != rev {
				t.Fatal("failed enumeration lost the observation or left an obsolete revision eligible for handoff")
			}
		})
	}
}
