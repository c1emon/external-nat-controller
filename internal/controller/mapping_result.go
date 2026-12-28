package controller

import (
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func truth(f mapping.Fact) string { return [...]string{"Unknown", "True", "False"}[f] }

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// One logical diagnosis must be independent of the device's endpoint
// order. A known failure does not settle another address's unknown result.
func endpointReason(endpoints []gateway.Endpoint) string {
	var reason string
	for _, ep := range endpoints {
		switch {
		case ep.Runtime.Result == "Mismatch":
			reason = "RuntimeMismatch"
		case ep.Runtime.Result == "Missing":
			if reason != "RuntimeMismatch" {
				reason = "RuntimeMissing"
			}
		case ep.Commit.Result == "Failed":
			if reason == "" {
				reason = "CommitFailed"
			}
		case ep.Commit.Result != "Succeeded" || ep.Runtime.Result != "Match":
			return "PendingVerification"
		}
	}
	return reason
}

func projectWaiting(x *api.MappingResult, d *gateway.Declaration, complete bool) string {
	dynamic := d.Mapping.AddressType == "Dynamic"
	if dynamic && complete && len(d.Endpoints)+len(d.Waiting) == 0 {
		for _, reason := range d.Reasons {
			switch reason {
			case "WaitingForAddress", "Stabilizing", "AddressAmbiguous", "LinkDown":
				return reason
			}
		}
	}
	if d.Phase == "Active" {
		for _, w := range d.Waiting {
			addr := gateway.ParseAddress(w.Address)
			if !dynamic && addr != gateway.ParseAddress(x.ExternalAddress) {
				continue
			}
			reason := "Unknown"
			switch w.Reason {
			case "WaitingForAddress", "Stabilizing", "CapacityExceeded", "EntryConflict", "LinkDown", "AdminConflict":
				reason = w.Reason
			}
			x.Waiting = append(x.Waiting, api.WaitingEntry{Address: addr.String(), Reason: reason})
		}
		slices.SortFunc(x.Waiting, func(a, b api.WaitingEntry) int {
			return gateway.ParseAddress(a.Address).Compare(gateway.ParseAddress(b.Address))
		})
	}
	return ""
}

func (v *responsibility) mappingResult(f mapping.Facts, decision api.Decision) api.MappingResult {
	m := v.Mapping
	dynamic := m.AddressType == "Dynamic"
	evidence := v.evidence(f.Observation)
	if dynamic && (f.InvalidatedRead || f.Observation.Revision != nil && *f.Observation.Revision != f.Revision) {
		evidence = mapping.Evidence{Uncertain: true}
	}
	x := api.MappingResult{
		Index: decision.Index, MappingID: m.MappingID, MappingVersion: v.Version, Group: v.Group, ExternalAddress: m.ExternalAddress,
		Family: m.Family, Mode: m.Mode, Protocol: m.Protocol, ExternalPort: int32(m.ExternalPort),
		TargetAddress: m.TargetAddress, TargetPort: int32(m.TargetPort),
		Reason: decision.Reason, Eligible: decision.Eligible, ConfigSynced: truth(evidence.Accepted),
	}
	if v.Base == "" || v.Version == "" && evidence.Accepted == mapping.Yes {
		x.ConfigSynced = "Unknown"
	}
	if v.EvidenceGap != nil {
		x.Reason, x.Eligible = "CapacityExceeded", "Unknown"
		return x
	}
	// Waiting is a property of this declaration at this revision. Never
	// join interface candidates or a previous endpoint version.
	var waitingReason, failure string
	if d := evidence.Declaration; d != nil && x.ConfigSynced == "True" && !f.InvalidatedRead &&
		f.Observation.Revision != nil && *f.Observation.Revision == f.Revision {
		waitingReason = projectWaiting(&x, d, evidence.CompleteSet)
		failure = endpointReason(d.Endpoints)
	}
	if x.Reason == "Existing" || dynamic && x.Reason == "DevicePaused" {
		switch {
		case evidence.Accepted == mapping.No && v.Version != "":
			x.Reason = "DeclarationMissing"
		case evidence.Accepted == mapping.Yes && evidence.Uncertain || v.risky() || dynamic && !evidence.CompleteSet:
			x.Reason = "PendingVerification"
		case failure != "" && x.Reason == "Existing":
			x.Reason = failure
		case waitingReason != "":
			x.Reason = waitingReason
			if x.Eligible == "True" {
				x.Eligible = "Unknown"
			}
		case len(x.Waiting) > 0:
			x.Reason = x.Waiting[0].Reason
		case dynamic && len(evidence.Entries) == 0:
			x.Reason = "PendingVerification"
		}
	}
	if !dynamic && len(x.Waiting) > 0 {
		return x
	}
	v.projectEndpoints(&x, f, decision, evidence)
	return x
}

func (v *responsibility) projectEndpoints(x *api.MappingResult, f mapping.Facts, decision api.Decision, evidence mapping.Evidence) {
	dynamic := v.Mapping.AddressType == "Dynamic"
	for _, h := range v.History {
		entry, seen := evidence.Entries[h.EndpointKey]
		if !dynamic && h.EndpointVersion != v.EndpointVersion || dynamic && evidence.Accepted == mapping.Yes && !seen {
			continue
		}
		uncertain := evidence.Uncertain
		if dynamic && evidence.CompleteSet && seen && entry.Commit == mapping.Yes {
			uncertain = false
		}
		applied, runtime := h.Commit, mapping.Unknown
		if applied == mapping.Yes && (v.risky() || v.Op != nil && v.Op.Pending || uncertain && f.Observation.Revision != nil) {
			applied = mapping.Unknown
		}
		if !h.InvalidatedAt.IsZero() {
			applied = mapping.No
			runtime = mapping.No
		}
		if v.Phase == "Stopped" || evidence.Accepted == mapping.No || evidence.Accepted == mapping.Yes && len(evidence.Entries) == 0 && !evidence.Uncertain {
			applied = mapping.No
		}
		if seen {
			if entry.Commit == mapping.No {
				applied = mapping.No
			}
			if decision.Eligible == "False" && !v.risky() && !uncertain && entry.Runtime == mapping.Yes {
				runtime = mapping.Yes
			}
			if v.Phase == "Active" && applied == mapping.Yes && decision.Eligible == "True" && !v.risky() && !uncertain &&
				h.Runtime == mapping.Yes && h.InvalidatedAt.IsZero() &&
				entry.Runtime == mapping.Yes && entry.CheckedAt.Equal(h.CheckedAt) {
				runtime = mapping.Yes
			}
		}
		historical := v.Phase == "Active" && v.Version == h.MappingVersion && !v.Cleaning && !v.Invalidated && !v.risky() &&
			(v.Op == nil || !v.Op.Pending) && h.InvalidatedAt.IsZero() && applied == mapping.Yes &&
			h.Runtime == mapping.Yes && !h.AppliedAt.IsZero() && !h.CheckedAt.IsZero() && decision.Eligible == "Unknown" &&
			(decision.Reason == "GatewayUnknown" || decision.Reason == "Unknown" || decision.Reason == "Backoff") && f.Observation.Revision == nil && !f.InvalidatedRead
		x.Endpoints = append(x.Endpoints, api.EndpointResult{
			PreviouslyConfirmed: historical,
			Address:             h.Address.String(), EndpointVersion: h.EndpointVersion,
			Eligible: x.Eligible, ConfigSynced: x.ConfigSynced,
			Applied: truth(applied), RuntimeVerified: truth(runtime),
			LastAppliedAt: stamp(h.AppliedAt), LastCheckedAt: stamp(h.CheckedAt),
		})
	}
}
