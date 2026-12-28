package controller

import (
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Aggregate only the authorized projection. Decisions without a logical
// result consume one slot. Endpoint evidence is never counted twice.
type tally struct {
	api.MappingSummary
	failed, unknown bool
	latest          time.Time
}

func (t *tally) reason(reason string) {
	switch reason {
	case "WaitingVIP", "WaitingGateway", "WaitingService", "WaitingForAddress", "Stabilizing", "AddressAmbiguous", "LinkDown",
		"PendingProtection", "ClaimPending", "ClaimDeleting", "ReservationModeChangePending", "CleanupPending",
		"Cleaning", "DeviceDeleting", "InterfaceNotReady", "StaticAddressUnavailable", "WaitingGroup", "Backoff", "Unconfirmed", "Frozen", "GatewayBlocked":
		t.Waiting++
	case "Unknown", "ServiceUnknown", "PolicyUnknown", "PolicyPending", "GatewayUnknown", "ClaimUnknown", "ClaimOwnerUnknown",
		"ClaimUnavailable", "OperationUnknown", "PendingVerification", "ProtectionUnknown", "GatewayHealthUnknown", "GatewayHealthDegraded", "ReservationUnknown",
		"IdentityUnknown", "DependencyUnknown", "ClaimCreateUnknown", "EvidenceIncomplete", "PolicyUnreadable", "ConnectionInvalid", "PermissionDenied", "RevisionConflict":
		t.unknown = true
	case "", "Existing":
		t.Waiting++
	default:
		t.failed = true
	}
}

func (t *tally) result(m api.MappingResult) {
	if len(m.Endpoints) == 0 && len(m.Waiting) == 0 {
		if m.ConfigSynced == "False" && m.MappingVersion != "" && m.Reason != "OperationUnknown" {
			t.failed = true
			return
		}
		if m.Reason == "Existing" && m.ConfigSynced != "True" {
			t.unknown = true
			return
		}
		t.reason(m.Reason)
		return
	}
	if m.Reason == "PendingVerification" || m.Reason == "OperationUnknown" {
		t.unknown = true
	}
	for _, w := range m.Waiting {
		t.Waiting++
		if w.Reason == "Unknown" {
			t.unknown = true
		}
	}
	if m.Eligible == "False" || m.ConfigSynced == "False" {
		t.failed = true
	} else if m.ConfigSynced != "True" || m.Eligible != "True" {
		t.unknown = true
	}
	for _, ep := range m.Endpoints {
		t.Attempted++
		if checked, err := time.Parse(time.RFC3339Nano, ep.LastCheckedAt); err == nil && checked.After(t.latest) {
			t.latest = checked
		}
		switch {
		case m.Eligible == "True" && m.ConfigSynced == "True" && ep.Eligible == "True" && ep.ConfigSynced == "True" &&
			ep.Applied == "True" && ep.RuntimeVerified == "True" && ep.LastCheckedAt != "" && ep.LastAppliedAt != "":
			t.Confirmed++
		case ep.PreviouslyConfirmed:
			t.Confirmed++
			t.unknown = true
		case ep.Eligible == "False" || ep.Applied == "False" || ep.RuntimeVerified == "False" || ep.ConfigSynced == "False" ||
			m.Reason == "RuntimeMismatch" || m.Reason == "RuntimeMissing" || m.Reason == "CommitFailed" || m.Reason == "Stopped":
			t.failed = true
		default:
			t.unknown = true
		}
	}
}

func assess(s *api.NATMappingStatus) tally {
	t := tally{}
	seen := make(map[string]bool, len(s.Mappings))
	for _, m := range s.Mappings {
		seen[m.MappingID] = true
		t.result(m)
	}
	for _, d := range s.Decisions {
		if d.MappingID == "" || !seen[d.MappingID] {
			t.reason(d.Reason)
		}
	}
	t.Listed = int64(len(s.Decisions))
	if s.Reason == "CapacityExceeded" {
		t.failed = true
	} else if s.Reason == "PendingVerification" {
		t.unknown = true
	} else if s.Reason != "" && t.Listed == 0 {
		t.reason(s.Reason)
	}
	t.LastCheckedAt = stamp(t.latest)
	switch {
	case t.unknown:
		t.State = "Degraded"
	case t.Confirmed > 0 && (t.failed || t.Waiting > 0):
		t.State = "PartialSuccess"
	case t.failed:
		t.State = "Failed"
	case t.Confirmed > 0 && t.Confirmed == t.Attempted:
		t.State = "Ready"
	default:
		t.State = "Pending"
	}
	return t
}

// Only disclosed identities can resolve the width of a variable scope.
// Anonymous cleanup and input-only rows count as listed, never as proof
// of which alternative was selected.
func capacityBounds(r mapping.Request, rows []api.Decision) (int64, int64) {
	members := make(map[string]int, len(rows))
	for _, d := range rows {
		if d.MappingID != "" {
			members[d.MappingID] = int(d.Index)
		}
	}
	return r.CapacityBounds(members)
}

func summarize(s *api.NATMappingStatus, r mapping.Request) {
	s.Summary = nil
	if s.Reason == "ReferenceDenied" || s.Reason == "PolicyUnknown" || s.Reason == "Withdrawn" || r.App.DeletionTimestamp != nil {
		return
	}
	if r.OverLimit && r.Reason == "" {
		s.Reason = "CapacityExceeded"
	}
	t := assess(s)
	if s.Reason == "CapacityExceeded" {
		t.Limit = int64(r.Policy.MappingLimit())
		// A mixed selection with no retained evidence for its individual
		// widths cannot be revalidated from an aggregate after revocation.
		// Publish the reproducible lower bound in both passes. The actual
		// plan count still gates admission and submission.
		if low, high := capacityBounds(r, s.Decisions); low < r.LogicalCount && r.LogicalCount < high {
			r.LogicalCount, r.CountLowerBound = low, true
		}
		t.Unexpanded = max(0, r.LogicalCount-t.Listed)
		t.LowerBound = r.CountLowerBound
	}
	s.Summary = &t.MappingSummary
}

// Keep transition time stable across identical publications and reason
// changes that leave the condition's truth value unchanged.
func mappingReady(a *api.NATMapping, s *api.NATMappingStatus) {
	value, reason := metav1.ConditionFalse, "Pending"
	if s.Summary != nil {
		reason = s.Summary.State
		switch reason {
		case "Ready":
			value = metav1.ConditionTrue
		case "Degraded":
			value = metav1.ConditionUnknown
			if s.Summary.Waiting > 0 || assess(s).failed {
				value = metav1.ConditionFalse
			}
		}
	} else if s.Reason == "PolicyUnknown" || s.Reason == "ServiceUnknown" {
		value, reason = metav1.ConditionUnknown, "Degraded"
	} else if s.Reason == "ReferenceDenied" || s.Reason == "Withdrawn" {
		reason = s.Reason
	}
	s.Conditions = nil
	if old := meta.FindStatusCondition(a.Status.Conditions, "Ready"); old != nil {
		s.Conditions = append(s.Conditions, *old)
	}
	meta.SetStatusCondition(&s.Conditions, metav1.Condition{Type: "Ready", Status: value, Reason: reason, ObservedGeneration: s.ObservedGeneration})
}
