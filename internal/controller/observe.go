package controller

import (
	"slices"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func clearView(o gateway.Observation) bool {
	return mapping.CompleteCoverage(o.Coverage) && o.Protection.Complete && !observedRisk(o)
}

func observedRisk(o gateway.Observation) bool {
	if len(o.Risks) != 0 {
		return true
	}
	for _, d := range o.Mappings {
		if unresolved(d.Deviations) {
			return true
		}
	}
	return false
}

func (v *responsibility) checkRisk(f mapping.Facts, current bool) {
	o := f.Observation
	if f.InvalidatedRead || observedRisk(o) || f.Additional != nil && observedRisk(*f.Additional) {
		v.expireReview()
		// A gateway may clear its index before this journal is current.
		// Preserve the device barrier even when every deviation is scoped.
		// Never downgrade uncertainty from a prior round or receipt.
		keys := unsafeTargets(slices.Clone(v.ScopedRisk), f)
		if !boundedDetail(keys) {
			v.Unscoped = true
		} else {
			v.ScopedRisk = keys
			if len(keys) > 0 && current && !f.InvalidatedRead && scopedObservation(o, f.Revision) &&
				(f.Additional == nil || scopedObservation(*f.Additional, f.Revision)) {
				return
			}
		}
		v.RiskUnknown = true
		return
	}
	if !current || !v.risky() || o.Revision == nil || *o.Revision != f.Revision || !gateway.ValidVersion(f.Revision) ||
		!clearView(o) || !gatewayProtectionActive(o.Protection) {
		return
	}
	for _, op := range []*operation{v.CreateOp, v.Op} {
		if op != nil && (gateway.Compare(f.Revision, op.Expected) < 0 || op.Revision != "" && gateway.Compare(f.Revision, op.Revision) < 0) {
			return
		}
	}
	if v.Version != "" && gateway.Compare(f.Revision, v.Version) < 0 {
		return
	}
	v.Unscoped = false
	v.RiskUnknown = false
	v.ScopedRisk = nil
	v.Risks = nil
}

func (v *responsibility) inspect(o gateway.Observation, eligible bool) mapping.Evidence {
	v.resolveRestore(o)
	p := v.prior()
	result := mapping.Inspect(p.Intent, o, &p.Evidence)
	if result.Accepted == mapping.No || result.Accepted == mapping.Yes && len(result.Entries) == 0 && !result.Uncertain && mapping.CompleteCoverage(o.Coverage) {
		for i := range v.History {
			v.History[i].Commit = mapping.No
			v.History[i].Runtime = mapping.Unknown
		}
	}
	if result.Accepted == mapping.Yes {
		v.accepted(result.MappingVersion)
		v.Phase = result.Phase
		if v.Op != nil && v.Op.Kind == "Create" {
			v.Op.Pending = false
		}
		// The original create won the race against a fencing delete.
		// A newer revision excludes the delayed delete. Keep a still
		// authorized declaration, but never undo a local withdrawal.
		if !v.Cleaning && v.Op != nil && v.Op.Kind == "Delete" && v.CreateOp != nil &&
			v.CreateOp.Pending && clearView(o) && gateway.Compare(*o.Revision, v.Op.Expected) > 0 {
			v.Op, v.CreateOp = v.CreateOp, nil
			v.Op.Pending = false
		}
		for _, d := range o.Mappings {
			if d.Mapping.MappingID == v.Mapping.MappingID {
				if boundedDetail(d.Deviations) {
					v.Deviations = d.Deviations
				} else {
					v.RiskUnknown = true
				}
			}
		}
		positive := eligible && !v.Cleaning && !result.Uncertain && mapping.CompleteCoverage(o.Coverage)
		for _, next := range result.History() {
			if v.EndpointVersion == "" || gateway.Compare(next.EndpointVersion, v.EndpointVersion) > 0 {
				v.EndpointVersion = next.EndpointVersion
			}
			if !positive {
				var old mapping.Entry
				for _, h := range v.History {
					if h.EndpointKey == next.EndpointKey {
						old = h.Entry
					}
				}
				if next.Commit == mapping.No {
					old.Commit = mapping.No
				}
				old.Runtime = mapping.Unknown
				next.Entry = old
			}
			found := false
			for i, h := range v.History {
				if next.EndpointKey == h.EndpointKey {
					v.History[i] = next
					found = true
					break
				}
			}
			if !found {
				v.History = append(v.History, next)
			}
		}
	}
	v.negative(o)
	return result
}

func (v *responsibility) negative(o gateway.Observation) {
	p := v.prior()
	evidence := mapping.Contrary(p.Intent, o, p.Evidence)
	if evidence.EndpointMismatch && v.Mapping.AddressType == "Direct" {
		// An unexpected Direct endpoint supplies no verified forwarding
		// target. Keep protection until a fresh complete observation.
		v.Cleaning, v.RiskUnknown, v.Unscoped = true, true, true
		v.expireReview()
	}
	v.History = evidence.History()
	for _, h := range v.History {
		if !h.InvalidatedAt.IsZero() && (v.EndpointVersion == "" || gateway.Compare(h.EndpointVersion, v.EndpointVersion) > 0) {
			v.EndpointVersion = h.EndpointVersion
		}
	}
}
