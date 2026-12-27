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

func scopedRisk(r gateway.Risk) bool {
	if r.Scope != "Mappings" || len(r.MappingIDs) == 0 || len(r.Deviations) == 0 {
		return false
	}
	return !slices.ContainsFunc(r.Deviations, func(d gateway.Deviation) bool { return !endpointKey.MatchString(deviationTarget(d)) })
}

func scopedObservation(o gateway.Observation, revision string) bool {
	if o.Revision == nil || *o.Revision != revision || !gateway.ValidVersion(revision) || !mapping.CompleteCoverage(o.Coverage) || !o.Protection.Complete {
		return false
	}
	for _, r := range o.Risks {
		if !scopedRisk(r) {
			return false
		}
	}
	for _, m := range o.Mappings {
		for _, d := range m.Deviations {
			if deviationTarget(d) == "*" {
				return false
			}
		}
	}
	return true
}

func affectsEndpoint(v *responsibility, name string) bool {
	return affectedBy(v, func(k string) bool { return name == "*" || k == "*" || k == name })
}

func affectedBy(v *responsibility, blocks func(string) bool) bool {
	if v.Unscoped || slices.ContainsFunc(v.ScopedRisk, blocks) {
		return true
	}
	matches := func(d gateway.Deviation) bool {
		k := deviationTarget(d)
		return k != "" && blocks(k)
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
	} else if gateway.ValidVersion(f.Revision) {
		g.Status.ClaimDrainBlocked = false
	}
	for _, o := range []*gateway.Observation{&f.Observation, f.Additional} {
		if o != nil && slices.ContainsFunc(o.Risks, func(r gateway.Risk) bool { return !scopedRisk(r) }) {
			g.Status.ClaimDrainBlocked = true
		}
	}
	g.Status.UnsafeEndpoints = unsafeTargets(keys, f)
}

func unsafeTargets(keys []string, f mapping.Facts) []string {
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
	return slices.Compact(keys)
}

func (e *Engine) endpointSafe(ctx context.Context, name string) bool {
	clear, err := e.gatewayRisksClear(ctx, endpointFilter(name))
	return err == nil && clear
}

func (e *Engine) gatewayRisksClear(ctx context.Context, blocks func(api.NATGatewayStatus) bool) (bool, error) {
	if e.writer == nil {
		return true, nil
	}
	var list api.NATGatewayList
	if err := e.Reader.List(ctx, &list); err != nil {
		return false, err
	}
	for _, g := range list.Items {
		if e.unresolvedRisk(g.Status, blocks) {
			return false, nil
		}
	}
	return true, nil
}

var endpointKey = regexp.MustCompile("^" + claimPrefix + "[0-9a-f]{56}$")

func endpointFilter(name string) func(api.NATGatewayStatus) bool {
	return func(s api.NATGatewayStatus) bool {
		return slices.ContainsFunc(s.UnsafeEndpoints, func(k string) bool { return name == "*" || k == name || !endpointKey.MatchString(k) })
	}
}

func (e *Engine) unresolvedEndpoint(s api.NATGatewayStatus, name string) bool {
	return e.unresolvedRisk(s, endpointFilter(name))
}

// During a failed status CAS the most recent negative observation
// may only exist in the pending closure. Across terms its scope is lost.
func (e *Engine) unresolvedRisk(s api.NATGatewayStatus, blocks func(api.NATGatewayStatus) bool) bool {
	if s.PendingRound != "" {
		if s.RoundTerm != e.writer.term {
			return true
		}
		if raw, ok := e.closing.Load(s.PendingRound); ok {
			if f := raw.(closure).observed; f != nil {
				pending := api.NATGateway{Status: s}
				trackUnsafe(&pending, *f)
				if blocks(pending.Status) {
					return true
				}
			}
		}
	}
	return blocks(s)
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
