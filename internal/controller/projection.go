package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Never forward arbitrary strings or IDs from a device or another application.
func (v *responsibility) projectReason(d *api.Decision, f mapping.Facts) {
	switch {
	case d.Reason == "LocalDenied" || d.Reason == "UnsupportedProfile":
		return
	case v.Op != nil && v.Op.Pending:
		d.Reason = "OperationUnknown"
	case f.Reason != "":
		d.Reason = f.Reason
	case v.risky():
		d.Reason = "PendingVerification"
	case v.Phase == "Stopped":
		d.Reason = "Stopped"
	case v.Phase == "Paused":
		d.Reason = "DevicePaused"
	case v.Phase == "Deleting":
		d.Reason = "DeviceDeleting"
	default:
		for _, m := range f.Observation.Mappings {
			if m.Mapping.MappingID != v.Mapping.MappingID || m.MappingVersion != v.Version || m.BaseRevision != v.Base {
				continue
			}
			for _, ep := range m.Endpoints {
				switch {
				case ep.Runtime.Result == "Mismatch":
					d.Reason = "RuntimeMismatch"
				case ep.Runtime.Result == "Missing":
					d.Reason = "RuntimeMissing"
				case ep.Commit.Result == "Failed":
					d.Reason = "CommitFailed"
				case ep.Commit.Result != "Succeeded" || ep.Runtime.Result != "Match":
					d.Reason = "PendingVerification"
				}
			}
		}
	}
}
