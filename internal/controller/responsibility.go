package controller

import (
	"encoding/json/v2"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func (v *responsibility) needsFence() bool {
	return v.Version == "" && v.Op != nil && v.Op.Pending &&
		(v.Op.Kind == "Create" || v.Op.Kind == "Delete" && v.CreateOp != nil && v.CreateOp.Pending)
}

func (v *responsibility) deleteDelayed() bool {
	return v.Op != nil && v.Op.Kind == "Delete" && v.Op.RetryAfter.After(time.Now())
}

func (v *responsibility) markWithdrawn() {
	v.Withdrawn = true
	v.EvidenceGap = nil
	v.CompactedExits = nil
}

func (v *responsibility) withdraw(o gateway.Observation, exclusive bool) {
	if v.Withdrawn {
		return
	}
	if v.Op == nil && v.Base == "" && v.Version == "" {
		if v.Cleaning && !v.risky() && !v.Creating {
			v.markWithdrawn()
		}
		return
	}
	if v.Op == nil || v.Op.Kind != "Delete" || !clearView(o) || !v.pastVersions(o) ||
		gateway.Compare(v.Op.Expected, v.Base) < 0 || v.CreateOp != nil && gateway.Compare(v.Op.Expected, v.CreateOp.Expected) < 0 ||
		!mapping.Withdrawn(v.Mapping, v.Op.Expected, o, exclusive) {
		return
	}
	v.Op.Pending = false
	if v.CreateOp != nil {
		v.CreateOp.Pending = false
		v.CreateOp.Provisional = nil
	}
	v.Cleaning = true
	v.markWithdrawn()
	v.Deviations = nil
}

func (v *responsibility) risky() bool {
	return v.Unscoped || v.RiskUnknown || len(v.ScopedRisk) > 0 || len(v.Risks) > 0 || unresolved(v.Deviations)
}

// A rejected Create retains its reservation and backoff. Only a subsequent
// explicit check denial can retire a preparation with no device exposure.
func (v *responsibility) deniedPreparation(f mapping.Facts) bool {
	if v.Cleaning || v.Creating || v.Base != "" || v.Version != "" || v.Op != nil || v.CreateOp != nil ||
		v.Review != nil || v.risky() || f.Reason != "" || f.InvalidatedRead || !gateway.ValidVersion(f.Revision) ||
		f.Decisions[v.Mapping.MappingID] != "Deny" || !gatewayProtectionActive(f.Status.Protection) {
		return false
	}
	for _, o := range []*gateway.Observation{&f.Observation, f.Additional} {
		if o == nil {
			continue
		}
		if o.Revision == nil || *o.Revision != f.Revision || !clearView(*o) || !gatewayProtectionActive(o.Protection) {
			return false
		}
		for _, d := range o.Mappings {
			if d.Mapping.MappingID == v.Mapping.MappingID {
				return false
			}
		}
	}
	return true
}

// Bound growth after write-ahead registration: two version strings, one
// risk set, protocol-enumerated effects, timestamps and journal overhead.
const (
	maxSavedVersion = 256
	maxDetailBytes  = 1024
	resultReserve   = 4096
)

func boundedDetail(detail any) bool {
	data, err := json.Marshal(detail)
	return err == nil && len(data) <= maxDetailBytes
}

func (v *responsibility) mergeRisks(in []gateway.Risk) {
	if len(in) == 0 {
		return
	}
	if len(in) > maxDetailBytes || !boundedDetail(append(v.Risks, in...)) {
		// Never truncate a list and treat the remainder as safe. Require a
		// fresh gateway-wide check before reuse, release or expansion.
		v.RiskUnknown = true
		v.Unscoped = true
		return
	}
	v.Risks = append(v.Risks, in...)
}

// register stages one journal update. Roll back only if the operation
// was never sent or the gateway definitively refused the revision.
func (v *responsibility) register(op *operation) (rollback func()) {
	previous, original, base := v.Op, v.CreateOp, v.Base
	if op.Kind == "Create" {
		v.Base = op.Expected
	} else if op.Kind == "Delete" && previous != nil && (previous.Kind == "Create" || previous.Kind == "Restore") {
		v.CreateOp = previous
	}
	v.Op = op
	return func() { v.Op, v.CreateOp, v.Base = previous, original, base }
}

func (v *responsibility) accepted(version string) {
	if v.Mapping.AddressType == "Dynamic" && gateway.Compare(v.EndpointVersion, version) < 0 {
		v.EndpointVersion = ""
	}
	if op := v.originalWrite(); op != nil && op.Expected == v.Base {
		if p := op.Provisional[version]; p != nil {
			v.History, v.EvidenceGap = p.History, p.Gap
		}
		op.Provisional = nil
	}
	v.Version = version
	v.Rejection = ""
	v.RetryAfter = time.Time{}
}

// recordReceipt returns true when a second write can clear Pending after
// persisting this receipt. Ambiguous outcomes remain pending. A cleanly
// rejected create can be retired in a single write.
func (v *responsibility) recordReceipt(out gateway.Receipt, err error, now time.Time) bool {
	op := v.Op
	if op.Kind == "Delete" {
		op.RetryAfter = now.Add(time.Second)
	}
	v.mergeRisks(out.Risks)
	if out.Revision != nil {
		if len(*out.Revision) > maxSavedVersion {
			v.RiskUnknown = true
			return false
		}
		op.Revision = *out.Revision
	}
	if len(out.Results) != 1 || out.Results[0].MappingID != v.Mapping.MappingID {
		return false
	}
	result := out.Results[0]
	if result.MappingVersion != nil && len(*result.MappingVersion) > maxSavedVersion {
		v.RiskUnknown = true
		return false
	}
	op.Outcome = result.Outcome
	op.Effects = result.Effects

	if err != nil {
		return false
	}
	switch result.Outcome {
	case "Accepted":
		if op.Kind == "Restore" && result.MappingVersion != nil {
			v.restored(op.Expected, *result.MappingVersion)
			return true
		}
		if op.Kind != "Create" || result.MappingVersion == nil {
			return false
		}
		v.accepted(*result.MappingVersion)
		return true
	case "Rejected", "Failed":
		if op.Kind == "Restore" && len(out.Risks) == 0 && len(result.Effects) == 0 {
			op.RetryAfter = now.Add(30 * time.Second)
			op.Pending = op.Rechecked
			return false
		}
		if op.Kind == "Create" && result.MappingVersion == nil && len(out.Risks) == 0 && len(result.Effects) == 0 {
			v.Base = ""
			v.RetryAfter = now.Add(30 * time.Second)
			v.Rejection = result.Outcome
			if result.Reason != nil {
				switch *result.Reason {
				case "InvalidEntry", "UnsupportedProfile", "LocalDenied", "PolicyUnreadable", "IdMismatch", "NotFound", "EntryConflict", "AdminConflict", "CapacityExceeded", "ExecutionBlocked", "EvidenceIncomplete", "NoAddress", "LinkDown":
					v.Rejection = *result.Reason
				}
			}
			v.Op = nil
		}
	case "Deleted":
		if op.Kind == "Delete" {
			op.RetryAfter = time.Time{}
			return true
		}
	}
	return false
}
