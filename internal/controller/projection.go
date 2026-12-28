package controller

import (
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Never forward arbitrary strings or IDs from a device or another application.
func (v *responsibility) projectReason(d *api.Decision, f mapping.Facts) {
	switch {
	case d.Reason == "LocalDenied" || d.Reason == "UnsupportedProfile":
		return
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
	}
}

func decisionOnly(reason string) bool {
	switch reason {
	case "Conflict", "Withdrawn", "Duplicate", "UnsupportedFeature", "NoMatchingMode",
		"FirewallGroupForbidden", "FirewallPortMismatch", "FirewallAddressIneligible":
		return true
	}
	return false
}

func cleanupDecision(d api.Decision, invalidated bool) api.Decision {
	reason := "Cleaning"
	if invalidated {
		reason = "ClaimInvalidated"
	}
	return api.Decision{Index: d.Index, Family: d.Family, Protocol: d.Protocol, Reason: reason, Eligible: "False"}
}

func (v *responsibility) rejectedCreate() bool {
	return v.Rejection != "" && v.Version == "" && (v.Op == nil || !v.Op.Pending)
}

// The journal can downgrade a prior publication before a fresh read.
// A retry can still carry an earlier rejection. A rejected Restore
// does not remove the accepted version. The bool permits a result.
func (v *responsibility) journalDecision(d api.Decision) (api.Decision, bool) {
	switch {
	case v == nil:
		return d, true
	case v.Cleaning || v.Invalidated:
		return cleanupDecision(d, v.Invalidated), false
	case v.Op != nil && v.Op.Pending:
		d.Reason, d.Eligible = "OperationUnknown", "Unknown"
	case v.Rejection != "":
		d.Reason, d.Eligible = v.Rejection, "False"
		return d, !v.rejectedCreate()
	}
	return d, true
}

func (row statusRow) project(q mapping.RequestPlan, f mapping.Facts, current bool, lookup reservationLookup) (api.Decision, *api.MappingResult) {
	d, p, v := row.decision, row.plan, row.entry
	if d.Reason == "Cleaning" {
		return d, nil
	}
	d.Eligible = "Unknown"
	switch {
	case d.Reason == "Denied":
		d.Eligible = "False"
		if v == nil || f.Decisions[v.Mapping.MappingID] != "Deny" {
			return d, nil
		}
		d.Reason = "LocalDenied"
	case d.Reason == "UnsupportedProfile":
		// A lost capability blocks writes but does not establish absence.
		d.Eligible = "False"
	case decisionOnly(d.Reason):
		d.Eligible = "False"
		return d, nil
	}
	if v == nil && (p == nil || p.Mapping.MappingID == "") {
		return d, nil
	}

	var fact reservationStatus
	if lookup != nil {
		fact = lookup(p, v)
	}
	var desired string
	if p != nil {
		desired = p.Reservation
	} else {
		desired = q.Policy.ReservationMode(v.Owner.Class)
	}
	if fact.priorMode != "" && fact.priorMode != desired && desired != "" {
		d.ReservationMode, d.DesiredMode = fact.priorMode, desired
		d.Reason = "ReservationModeChangePending"
	}
	if v == nil {
		if fact.reason != "" && d.DesiredMode == "" {
			d.Reason = fact.reason
		}
		return d, nil
	}

	d.MappingID, d.ReservationMode = v.Mapping.MappingID, v.Reservation
	if v.Reservation == "Cooperative" && v.ReservationUID != "" {
		d.ClaimName = endpointName(v.Candidate)
		d.ClaimState = claimState(v, fact)
	}
	if p != nil && fact.observed && fact.reason == "" && eligible(q, v, f, current) {
		d.Eligible = "True"
	}
	v.projectReason(&d, f)
	showClaim := v.Reservation == "Cooperative" || fact.claimAccess && strings.HasPrefix(fact.reason, "Claim")
	if showClaim && fact.reason != "" && d.DesiredMode == "" && d.Reason != "LocalDenied" {
		d.Reason = fact.reason
		if strings.HasPrefix(fact.reason, "ClaimRejected") || fact.reason == "ClaimInvalidated" {
			d.Eligible = "False"
		}
	}
	d, showResult := v.journalDecision(d)
	if !showResult {
		return d, nil
	}
	result := v.mappingResult(f, d)
	d.Reason, d.Eligible = result.Reason, result.Eligible
	return d, &result
}

func claimState(v *responsibility, fact reservationStatus) string {
	switch {
	case v.Intent == "Release":
		return "Releasing"
	case fact.observed && fact.reason == "":
		return "Reserved"
	case fact.reason == "ClaimPending":
		return "Pending"
	case strings.HasPrefix(fact.reason, "ClaimRejected"):
		return "Rejected"
	default:
		return "Unknown"
	}
}
