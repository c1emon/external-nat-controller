package controller

import (
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func unresolved(ds []gateway.Deviation) bool {
	for _, d := range ds {
		if d.Withdrawal != "Verified" {
			return true
		}
	}
	return false
}

// Only the current, stopped declaration can be restored. A verified
// deviation remains in the audit view until the device accepts Restore.
func (v *responsibility) restorable(f mapping.Facts) bool {
	o := f.Observation
	if v.Version == "" || v.Phase != "Stopped" || v.Cleaning || v.risky() || v.EvidenceGap != nil || v.Op == nil || v.Op.Pending && !v.sameRestore(f) || v.Op.Kind == "Delete" ||
		f.Decisions[v.Mapping.MappingID] != "Allow" || o.Revision == nil || *o.Revision != f.Revision || !clearView(o) {
		return false
	}
	ev := v.evidence(o)
	if ev.Accepted != mapping.Yes || ev.EndpointMismatch || ev.Phase != "Stopped" {
		return false
	}
	for _, d := range o.Mappings {
		if d.Mapping.MappingID != v.Mapping.MappingID {
			continue
		}
		for _, ep := range d.Endpoints {
			if ep.Runtime.Result != "Missing" {
				return false
			}
		}
		return true
	}
	return false
}

func (v *responsibility) sameRestore(f mapping.Facts) bool {
	return v.Op != nil && v.Op.Kind == "Restore" && v.Op.Pending && v.Op.Expected == f.Revision && v.Phase == "Stopped"
}
func (v *responsibility) restored(base, version string) {
	v.Base = base
	v.accepted(version)
	v.EndpointVersion = ""
	v.EvidenceGap = nil
	v.History = nil
	v.Deviations = nil
	v.Phase = ""
}

// Retain the old version until the gateway proves acceptance under the
// registered base. A pending delete may have raced the lost Restore.
func (v *responsibility) resolveRestore(o gateway.Observation) {
	op := v.Op
	if op != nil && op.Kind == "Delete" {
		op = v.CreateOp
	}
	if op == nil || op.Kind != "Restore" || !op.Pending || o.Revision == nil || !v.currentVersion(*o.Revision) {
		return
	}
	next := mapping.Inspect(mapping.Intent{Mapping: v.Mapping, BaseRevision: op.Expected}, o, nil)
	if next.Accepted == mapping.Yes {
		if v.Base != op.Expected {
			v.restored(op.Expected, next.MappingVersion)
		}
		op.Pending = false
	} else if clearView(o) && gateway.Compare(*o.Revision, op.Expected) > 0 && mapping.Inspect(v.intent(), o, nil).Accepted == mapping.Yes {
		op.Pending = false
	}
}
