package controller

import (
	"slices"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Keep facts under the pending operation and candidate mapping version,
// separate from the accepted declaration (which may still be Stopped).
type provisionalEvidence struct {
	History []mapping.History
	Gap     *time.Time `json:",omitempty"`
}

func (v *responsibility) originalWrite() *operation {
	if v.Op != nil && v.Op.Kind == "Delete" {
		return v.CreateOp
	}
	return v.Op
}

func (v *responsibility) awaitingVersion(op *operation) bool {
	return op != nil && op.Pending && v.Mapping.AddressType == "Dynamic" &&
		(op.Kind == "Create" && v.Version == "" && v.Base == op.Expected ||
			op.Kind == "Restore" && v.Version != "" && gateway.Compare(op.Expected, v.Version) >= 0)
}

func (v *responsibility) validEndpointVersion() bool {
	if v.EndpointVersion == "" {
		return true
	}
	if !gateway.ValidVersion(v.EndpointVersion) {
		return false
	}
	if v.Version != "" {
		return gateway.Compare(v.EndpointVersion, v.Version) >= 0
	}
	// A lost Create can leave only a version fence. Keep it through
	// withdrawal so a stale follow-up read cannot authorize handoff.
	op := v.originalWrite()
	return op != nil && op.Kind == "Create" && op.Expected == v.Base && gateway.ValidVersion(v.Base) &&
		gateway.Compare(v.EndpointVersion, v.Base) > 0 && (op.Pending || v.Withdrawn)
}

func (v *responsibility) validProvisional(op *operation) bool {
	if op != v.originalWrite() || !v.awaitingVersion(op) || !gateway.ValidVersion(op.Expected) {
		return false
	}
	for version, p := range op.Provisional {
		if p == nil || !gateway.ValidVersion(version) || gateway.Compare(version, op.Expected) <= 0 ||
			gateway.Compare(v.EndpointVersion, version) < 0 {
			return false
		}
		in := mapping.Intent{Mapping: v.Mapping, BaseRevision: op.Expected, MappingVersion: version}
		if _, ok := mapping.RestoreHistory(in, p.History); !ok {
			return false
		}
		for _, h := range p.History {
			if gateway.Compare(h.EndpointVersion, v.EndpointVersion) > 0 || h.Commit != mapping.No ||
				h.Runtime == mapping.Yes || !h.AppliedAt.IsZero() || !h.CheckedAt.IsZero() {
				return false
			}
		}
	}
	return true
}

func (v *responsibility) retainProvisional(o gateway.Observation) {
	op := v.originalWrite()
	if !v.awaitingVersion(op) {
		return
	}
	in := mapping.Intent{Mapping: v.Mapping, BaseRevision: op.Expected}
	version := mapping.CandidateVersion(in, o)
	if version == "" {
		return
	}
	// The declaration itself fences older absence, even before any
	// endpoint exists. This does not establish logical acceptance.
	if gateway.Compare(version, v.EndpointVersion) > 0 {
		v.EndpointVersion = version
	}
	in.MappingVersion = version
	p := op.Provisional[version]
	if p == nil {
		p = &provisionalEvidence{}
	}
	prev, _ := mapping.RestoreHistory(in, p.History)
	history := mapping.Contrary(in, o, prev).History()
	for _, h := range history {
		if gateway.Compare(h.EndpointVersion, v.EndpointVersion) > 0 {
			v.EndpointVersion = h.EndpointVersion
		}
	}
	// Positive or unknown partial attempts supply only a revision fence.
	p.History = slices.DeleteFunc(history, func(h mapping.History) bool { return h.Commit != mapping.No })
	if len(p.History) > 0 {
		if op.Provisional == nil {
			op.Provisional = make(map[string]*provisionalEvidence)
		}
		op.Provisional[version] = p
	}
}

func (v *responsibility) compactProvisional() {
	if op := v.originalWrite(); op != nil {
		for _, p := range op.Provisional {
			for _, h := range p.History {
				if !h.InvalidatedAt.IsZero() && (p.Gap == nil || h.InvalidatedAt.After(*p.Gap)) {
					p.Gap = &h.InvalidatedAt
				}
			}
			p.History = nil
		}
	}
}
