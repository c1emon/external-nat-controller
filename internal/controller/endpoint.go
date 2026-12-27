package controller

import (
	"context"
	"regexp"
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
	if v.Unscoped {
		return true
	}
	matches := func(d gateway.Deviation) bool {
		k := deviationTarget(d)
		return k != "" && (name == "*" || k == "*" || k == name)
	}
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
	if f.InvalidatedRead || !clearView(f.Observation) || f.Observation.Revision == nil || *f.Observation.Revision != f.Revision {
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
		if e.unresolvedEndpoint(g.Status, name) {
			return false
		}
	}
	return true
}

var endpointKey = regexp.MustCompile("^" + claimPrefix + "[0-9a-f]{56}$")

// During a failed status CAS the most recent negative observation
// may only exist in the pending closure. Across terms its scope is lost.
func (e *Engine) unresolvedEndpoint(s api.NATGatewayStatus, name string) bool {
	if s.PendingRound != "" {
		if s.RoundTerm != e.writer.term {
			return true
		}
		if raw, ok := e.closing.Load(s.PendingRound); ok {
			if f := raw.(closure).observed; f != nil {
				pending := api.NATGateway{Status: s}
				trackUnsafe(&pending, *f)
				if name == "*" && len(pending.Status.UnsafeEndpoints) > 0 || slices.Contains(pending.Status.UnsafeEndpoints, "*") || slices.Contains(pending.Status.UnsafeEndpoints, name) {
					return true
				}
			}
		}
	}
	return slices.ContainsFunc(s.UnsafeEndpoints, func(k string) bool { return name == "*" || k == name || !endpointKey.MatchString(k) })
}
func (v *responsibility) unusedIndependent(s Snapshot) bool {
	if !s.Current || s.Policy == nil || v.Reservation != "Independent" || v.Op != nil || v.Base != "" || v.Version != "" || v.risky() {
		return false
	}
	mode := s.Policy.VIP.ByClass[v.Owner.Class]
	if mode == "" {
		mode = s.Policy.VIP.Default
	}
	return mode == "Cooperative"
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
	return a.Requester == b.Requester && a.RequestGeneration == b.RequestGeneration && a.Mapping.TargetAddress == b.Mapping.TargetAddress && a.Mapping.TargetPort == b.Mapping.TargetPort && a.Mapping.Protocol == b.Mapping.Protocol && a.Reservation == b.Reservation && a.Owner.ServiceUID == b.Owner.ServiceUID && a.Owner.Class == b.Owner.Class && a.Service == b.Service && a.ReservationUID == b.ReservationUID && a.RequestID == b.RequestID && a.ReservationGeneration == b.ReservationGeneration && a.Intent == b.Intent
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
