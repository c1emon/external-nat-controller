package controller

import (
	"context"
	"regexp"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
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
	ip := gateway.ParseAddress(*d.TargetAddress)
	if !ip.IsValid() {
		return "*"
	}
	return endpointName(mapping.Candidate{Mapping: gateway.Mapping{TargetAddress: ip.String(), TargetPort: *d.TargetPort, Protocol: *d.Protocol}})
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

var endpointKey = regexp.MustCompile("^" + claim.Prefix + "[0-9a-f]{56}$")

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
