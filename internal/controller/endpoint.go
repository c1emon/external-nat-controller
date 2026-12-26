package controller

import (
	"context"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func deviationTarget(d gateway.Deviation) string {
	if d.Withdrawal == "Verified" {
		return ""
	}
	if d.TargetAddress == nil || d.TargetPort == nil || d.Protocol == nil {
		return "*"
	}
	return endpointName(mapping.Candidate{Mapping: gateway.Mapping{TargetAddress: *d.TargetAddress, TargetPort: *d.TargetPort, Protocol: *d.Protocol}})
}

func affectsEndpoint(v *responsibility, name string) bool {
	matches := func(d gateway.Deviation) bool { k := deviationTarget(d); return k == "*" || k == name }
	if slices.ContainsFunc(v.Deviations, matches) {
		return true
	}
	for _, risk := range v.Risks {
		if slices.ContainsFunc(risk.Deviations, matches) {
			return true
		}
	}
	return false
}

// Orphan deviations may be observed on a gateway with no journals.
func trackUnsafe(g *api.NATGateway, f mapping.Facts) {
	var keys []string
	if f.InvalidatedRead || !mapping.CompleteCoverage(f.Observation.Coverage) || !f.Observation.Protection.Complete || f.Observation.Revision == nil || *f.Observation.Revision != f.Revision {
		keys = slices.Clone(g.Status.UnsafeEndpoints)
	}
	add := func(ds []gateway.Deviation) {
		for _, d := range ds {
			if k := deviationTarget(d); k != "" {
				keys = append(keys, k)
			}
		}
	}
	for _, o := range []*gateway.Observation{&f.Observation, f.Additional} {
		if o == nil {
			continue
		}
		for _, d := range o.Mappings {
			add(d.Deviations)
		}
		for _, r := range o.Risks {
			add(r.Deviations)
		}
	}
	slices.Sort(keys)
	g.Status.UnsafeEndpoints = slices.Compact(keys)
}

func (e *Engine) endpointSafe(ctx context.Context, name string) bool {
	if e.writer == nil {
		return true
	}
	var list api.NATGatewayList
	if e.Reader.List(ctx, &list) != nil {
		return false
	}
	for _, g := range list.Items {
		if slices.Contains(g.Status.UnsafeEndpoints, name) || slices.Contains(g.Status.UnsafeEndpoints, "*") {
			return false
		}
	}
	return true
}

func (db inventory) mode(c mapping.Candidate) string {
	for _, r := range db {
		for _, v := range r.Entries {
			if endpointName(v.Candidate) == endpointName(c) {
				return v.Reservation
			}
		}
	}
	return ""
}
func (db inventory) share(c mapping.Candidate) (*responsibility, bool) {
	var ref *responsibility
	name := endpointName(c)
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Owner.MappingUID == c.Owner.MappingUID && v.Owner.ServiceUID != c.Owner.ServiceUID || affectsEndpoint(v, name) {
				return nil, false
			}
			if endpointName(v.Candidate) != name {
				continue
			}
			if v.Owner.ServiceUID != c.Owner.ServiceUID || v.Owner.Class != c.Owner.Class || v.Reservation != c.Reservation || v.Cleaning || v.Invalidated || v.risky() || v.Mapping.MappingID != c.Mapping.MappingID && v.Op != nil && v.Op.Pending {
				return nil, false
			}
			if ref != nil && !sameProtection(ref, v) {
				return nil, false
			}
			ref = v
		}
	}
	return ref, true
}
func sameProtection(a, b *responsibility) bool {
	return a.Reservation == b.Reservation && a.Owner.ServiceUID == b.Owner.ServiceUID && a.Owner.Class == b.Owner.Class && a.Service == b.Service && a.ReservationUID == b.ReservationUID && a.RequestID == b.RequestID && a.ReservationGeneration == b.ReservationGeneration && a.Intent == b.Intent
}

func (db inventory) handoff(v *responsibility) (shared, safe bool) {
	name := endpointName(v.Candidate)
	for _, r := range db {
		for _, other := range r.Entries {
			if other == v {
				continue
			}
			if affectsEndpoint(other, name) {
				return false, false
			}
			if endpointName(other.Candidate) != name {
				continue
			}
			// The other journal remains authoritative even if its gateway is
			// offline or its operation is pending. Never issue Release here.
			if other.Creating || !sameProtection(other, v) {
				return false, false
			}
			shared = true
		}
	}
	return shared, true
}
