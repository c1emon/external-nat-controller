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
	if !current || !v.risky() || o.Revision == nil || *o.Revision != f.Revision || !gateway.ValidVersion(f.Revision) || !clearView(o) {
		return
	}
	if !gatewayProtectionActive(o.Protection) || reportsRetirement(f.Status.Protection) {
		// Permanent retirement cannot produce another active view. Clear
		// read uncertainty only for cleanup after every write is fenced.
		if v.Cleaning && v.RiskUnknown && deviceRetirementEvidence(f) && v.pastWrites(o) {
			v.RiskUnknown = false
		}
		return
	}
	for _, op := range []*operation{v.CreateOp, v.Op} {
		if op != nil && (gateway.Compare(f.Revision, op.Expected) < 0 || op.Revision != "" && gateway.Compare(f.Revision, op.Revision) < 0) {
			return
		}
	}
	if !v.currentVersion(f.Revision) {
		return
	}
	v.Unscoped = false
	v.RiskUnknown = false
	v.ScopedRisk = nil
	v.Risks = nil
}

// EndpointVersion is a lower bound on a trustworthy device revision,
// including after that particular endpoint has disappeared.
func (v *responsibility) currentVersion(revision string) bool {
	return gateway.Compare(revision, v.Version) >= 0 && gateway.Compare(revision, v.EndpointVersion) >= 0
}

func (v *responsibility) evidence(o gateway.Observation) mapping.Evidence {
	if o.Revision != nil && !v.currentVersion(*o.Revision) {
		return mapping.Evidence{Uncertain: true}
	}
	p := v.prior()
	return mapping.Inspect(p.Intent, o, &p.Evidence)
}

func (v *responsibility) inspect(o gateway.Observation, eligible bool) mapping.Evidence {
	v.resolveRestore(o)
	result := v.evidence(o)
	if op := v.originalWrite(); result.Accepted == mapping.Yes && v.Version == "" && op != nil && len(op.Provisional) != 0 {
		// The first complete Create read must already respect contrary
		// facts retained before the logical version was known.
		v.accepted(result.MappingVersion)
		result = v.evidence(o)
	}
	dynamic := v.Mapping.AddressType == "Dynamic"
	if v.EvidenceGap != nil && (result.CompleteSet || clearView(o) && stoppedAndClear(result)) {
		// A compacted negative could have belonged to any retained
		// address. Require fresh proof before promoting a match.
		gap := v.EvidenceGap
		v.EvidenceGap = nil
		for _, e := range result.Entries {
			if !(e.Runtime == mapping.No && !e.InvalidatedAt.Before(*gap) ||
				e.Runtime == mapping.Yes && e.CheckedAt.After(*gap)) {
				v.EvidenceGap = gap
				break
			}
		}
	}
	if dynamic && result.Accepted == mapping.No && result.CompleteSet {
		v.History = nil
	} else if !dynamic && (result.Accepted == mapping.No || result.Accepted == mapping.Yes && len(result.Entries) == 0 && !result.Uncertain && mapping.CompleteCoverage(o.Coverage)) {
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
		if boundedDetail(result.Declaration.Deviations) {
			v.Deviations = result.Declaration.Deviations
		} else {
			v.RiskUnknown = true
		}
		v.mergeHistory(result, eligible && !v.Cleaning && v.EvidenceGap == nil)
	}
	if dynamic && result.CompleteSet && v.Version != "" {
		// Partial reads may raise the cleanup fence without showing
		// every surviving key. Only a complete set can retire keys.
		v.CompleteThrough = v.EndpointVersion
		v.CompactedExits = nil
	}
	v.negative(o)
	return result
}

func (v *responsibility) mergeHistory(result mapping.Evidence, eligible bool) {
	dynamic := v.Mapping.AddressType == "Dynamic"
	positive := eligible && result.CompleteSet && (dynamic || !result.Uncertain)
	previous := make(map[mapping.EndpointKey]mapping.Entry, len(v.History))
	var retained []mapping.History
	for _, h := range v.History {
		previous[h.EndpointKey] = h.Entry
		if _, seen := result.Entries[h.EndpointKey]; !seen && !(dynamic && result.CompleteSet) {
			retained = append(retained, h)
		}
	}
	for key, next := range result.Entries {
		if gateway.Compare(key.EndpointVersion, v.EndpointVersion) > 0 {
			v.EndpointVersion = key.EndpointVersion
		}
		if !positive {
			old := previous[key]
			if next.Commit == mapping.No {
				old.Commit = mapping.No
			}
			old.Runtime = mapping.Unknown
			next = old
		}
		retained = append(retained, mapping.History{EndpointKey: key, Entry: next})
	}
	// negative sorts all retained keys, also for an incomplete read.
	v.History = retained
}

func (v *responsibility) negative(o gateway.Observation) {
	v.retainProvisional(o)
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
		if gateway.Compare(h.EndpointVersion, v.EndpointVersion) > 0 {
			v.EndpointVersion = h.EndpointVersion
		}
	}
}
