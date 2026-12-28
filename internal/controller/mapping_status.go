package controller

import (
	"context"
	"reflect"
	"strings"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Build the public failure from scratch. A missing Service is a wait on
// first use, but a confirmed loss while its old entry is being cleaned up.
func unavailableStatus(a *api.NATMapping, reason string, rec *record) api.NATMappingStatus {
	s := api.NATMappingStatus{ObservedGeneration: a.Generation, Reason: reason, Eligible: "Unknown"}
	switch reason {
	case "ReferenceDenied", "NotLoadBalancer", "Withdrawn", "Cleaning", "ClaimInvalidated":
		s.Eligible = "False"
	case "WaitingService":
		if rec != nil {
			for _, v := range rec.Entries {
				if v.Cleaning {
					s.Eligible = "False"
					break
				}
			}
		}
	}
	if a.DeletionTimestamp != nil {
		s.Eligible = "False"
	}
	return s
}

// Only start and completion may change the journal binding. Keep the
// original object (including its resource version) on a failed write.
func (e *Engine) publishStatus(ctx context.Context, a *api.NATMapping, s api.NATMappingStatus) error {
	s.StartedUID = a.Status.StartedUID
	s.StartBinding = a.Status.StartBinding
	s.CompletedUID = a.Status.CompletedUID
	s.CompletedDeletion = a.Status.CompletedDeletion
	if reflect.DeepEqual(s, a.Status) {
		return nil
	}
	next := a.DeepCopy()
	next.Status = s
	if err := e.Client.Status().Update(ctx, next); err != nil {
		return err
	}
	*a = *next
	return nil
}

func unavailableReason(r mapping.Request) string {
	if r.Reason == "" && r.App.DeletionTimestamp != nil {
		return "Withdrawn"
	}
	return r.Reason
}

// Only resolved, authorized choices may expose progress. In particular,
// never reconstruct indices from old public status or journal iteration order.
func cleaningChoice(r mapping.Request, ch mapping.Choice, rec *record) bool {
	if rec == nil || r.Reason != "" {
		return false
	}
	for _, o := range ch.Options {
		if v := rec.Entries[o.Mapping.MappingID]; v != nil && v.Cleaning {
			return true
		}
	}
	if ch.Reason == "WaitingVIP" {
		for _, v := range rec.Entries {
			if v.Cleaning && ch.MissingTarget(r.Gateway, v.Candidate) {
				return true
			}
		}
	}
	return false
}

func inactiveStatus(r mapping.Request, reason string, rec *record) api.NATMappingStatus {
	s := unavailableStatus(r.App, reason, rec)
	if r.Reason == "" && (reason == "Withdrawn" || reason == "Cleaning") {
		for _, ch := range r.Choices {
			if cleaningChoice(r, ch, rec) {
				s.Decisions = append(s.Decisions, api.Decision{Index: int32(ch.Index), Family: ch.Family, Protocol: ch.Protocol, Reason: "Cleaning", Eligible: "False"})
			}
		}
	}
	return s
}

// Best effort before any management request. A failed status update must
// never discard the cleanup decision or postpone an independently safe delete.
func (c *cycle) invalidate(ctx context.Context) {
	for _, q := range c.input.Requests {
		a := q.App
		if a.DeletionTimestamp == nil && len(a.Status.Mappings) == 0 && len(a.Status.Decisions) == 0 && len(a.Status.CleanupReviews) == 0 {
			continue
		}
		reason := unavailableReason(q)
		if rec := c.db[string(a.UID)]; rec != nil && reason == "" {
			for _, m := range a.Status.Mappings {
				if v := rec.Entries[m.MappingID]; v != nil && v.Cleaning {
					reason = "Cleaning"
					if v.Invalidated {
						reason = "ClaimInvalidated"
					}
					break
				}
			}
		}
		next := a.Status
		if reason != "" {
			next = inactiveStatus(q, reason, c.db[string(a.UID)])
		}
		if len(a.Status.CleanupReviews) > 0 {
			next.CleanupReviews = nil
			c.publicReviews(&next, q)
		}
		_ = c.publishStatus(ctx, a, next)
	}
}

// A broken journal must block effects, but cannot justify publishing a
// previously authorized target. Read only the committed policy, never the
// candidate, and update status with the live object's UID and RV.
func (e *Engine) redactDenied(ctx context.Context, b Batch) {
	p := e.Read(ctx).Policy
	var apps api.NATMappingList
	if e.Reader.List(ctx, &apps) != nil {
		return
	}
	for i := range apps.Items {
		a := &apps.Items[i]
		if b.Name != "" && string(a.Spec.Gateway) != b.Name {
			continue
		}
		if p.Reference(a.Namespace, target(a).Namespace) {
			continue
		}
		reason := "ReferenceDenied"
		if p == nil {
			reason = "PolicyUnknown"
		}
		_ = e.publishStatus(ctx, a, unavailableStatus(a, reason, nil))
	}
}

func truth(f mapping.Fact) string { return [...]string{"Unknown", "True", "False"}[f] }

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (e *Engine) results(ctx context.Context, r mapping.Request, plans []mapping.Plan, db inventory, f mapping.Facts, current bool) api.NATMappingStatus {
	rec := db[string(r.App.UID)]
	if reason := unavailableReason(r); reason != "" {
		return inactiveStatus(r, reason, rec)
	}
	s := api.NATMappingStatus{ObservedGeneration: r.App.Generation, Eligible: "Unknown"}
	for _, p := range plans {
		d, ok := p.DecisionFor(r)
		if !ok {
			continue
		}
		// Plans emits one decision per choice in resolution order. Several
		// distinct VIPs can share the same group index.
		slot := len(s.Decisions)
		if d.Reason == "WaitingVIP" && slot < len(r.Choices) && cleaningChoice(r, r.Choices[slot], rec) {
			d.Reason, d.Eligible = "Cleaning", "False"
			s.Decisions = append(s.Decisions, d)
			continue
		}
		s.Decisions = append(s.Decisions, d)
		decision := &s.Decisions[len(s.Decisions)-1]
		decision.Eligible = "Unknown"
		switch p.Reason {
		case "Denied":
			decision.Eligible = "False"
			if rec == nil || rec.Entries[p.Mapping.MappingID] == nil || f.Decisions[p.Mapping.MappingID] != "Deny" {
				continue
			}
			decision.Reason = "LocalDenied"
		case "UnsupportedProfile":
			// A lost capability blocks writes but does not establish absence.
			decision.Eligible = "False"
		case "Conflict", "Withdrawn", "Duplicate", "UnsupportedFeature", "NoMatchingMode":
			decision.Eligible = "False"
			continue
		}
		if p.Mapping.MappingID != "" {
			if prior := db.mode(p.Candidate); prior != "" && prior != p.Reservation && p.Reservation != "" {
				decision.ReservationMode = prior
				decision.DesiredMode = p.Reservation
				decision.Reason = "ReservationModeChangePending"
			}
		}
		m := p.Mapping
		if rec == nil || rec.Entries[m.MappingID] == nil {
			if p.Action == mapping.Add && (p.Reservation == "Cooperative" || p.Reservation == "Independent" && e.ClaimAccess) && decision.DesiredMode == "" && p.Reason != "Denied" {
				if p.Reservation == "Cooperative" && !e.canReserve(ctx, p.Candidate, target(r.App)) {
					decision.Reason = "ClaimOwnerUnknown"
				} else if x, err := e.lookupClaim(ctx, p.Candidate); err != nil {
					decision.Reason = "ClaimUnavailable"
				} else if x != nil && p.Reservation == "Independent" && e.ownsClaim(x) {
					decision.ReservationMode = "Cooperative"
					decision.DesiredMode = "Independent"
					decision.Reason = "ReservationModeChangePending"
				} else if x != nil {
					if ref, ok := db.share(p.Candidate); !ok || ref == nil || !e.ownsClaim(x) || !ref.matchesClaim(x) {
						decision.Reason = "ClaimConflict"
					}
				}
			}
			continue
		}
		v := rec.Entries[m.MappingID]
		if v.Cleaning || v.Invalidated {
			decision.Eligible = "False"
			decision.Reason = "Cleaning"
			if v.Invalidated {
				decision.Reason = "ClaimInvalidated"
			}
			continue
		}
		if v.Rejection != "" {
			decision.Reason = v.Rejection
			decision.Eligible = "False"
			continue
		}
		reason := e.reservationReason(ctx, v, false)
		ready := eligible(r, v, f, plans, current) && reason == ""
		if ready {
			decision.Eligible = "True"
		}
		v.projectReason(decision, f)
		if (v.Reservation == "Cooperative" || e.ClaimAccess && strings.HasPrefix(reason, "Claim")) && reason != "" && decision.DesiredMode == "" && p.Reason != "Denied" {
			decision.Reason = reason
			if strings.HasPrefix(reason, "ClaimRejected") || reason == "ClaimInvalidated" {
				decision.Eligible = "False"
			}
		}
		s.Mappings = append(s.Mappings, v.mappingResult(p, f, *decision))
	}
	if len(s.Decisions) == 1 {
		s.Eligible = s.Decisions[0].Eligible
		if s.Decisions[0].Reason == "Cleaning" || s.Decisions[0].Reason == "ClaimInvalidated" {
			s.Reason = s.Decisions[0].Reason
		}
	}
	return s
}

func (v *responsibility) mappingResult(p mapping.Plan, f mapping.Facts, decision api.Decision) api.MappingResult {
	m := p.Mapping
	prior := v.prior()
	evidence := mapping.Inspect(prior.Intent, f.Observation, &prior.Evidence)
	x := api.MappingResult{
		Index: decision.Index, MappingID: m.MappingID, MappingVersion: v.Version, Group: v.Group,
		Family: m.Family, Mode: m.Mode, Protocol: m.Protocol, ExternalPort: int32(m.ExternalPort),
		TargetAddress: m.TargetAddress, TargetPort: int32(m.TargetPort),
		Reason: decision.Reason, Eligible: decision.Eligible, ConfigSynced: truth(evidence.Accepted),
	}
	if v.Base == "" || v.Version == "" && evidence.Accepted == mapping.Yes {
		x.ConfigSynced = "Unknown"
	}
	for _, h := range v.History {
		if h.EndpointVersion != v.EndpointVersion {
			continue
		}
		applied, runtime := h.Commit, mapping.Unknown
		if applied == mapping.Yes && (v.risky() || v.Op != nil && v.Op.Pending || evidence.Uncertain && f.Observation.Revision != nil) {
			applied = mapping.Unknown
		}
		if !h.InvalidatedAt.IsZero() {
			applied = mapping.No
			runtime = mapping.No
		}
		if v.Phase == "Stopped" || evidence.Accepted == mapping.No || evidence.Accepted == mapping.Yes && len(evidence.Entries) == 0 && !evidence.Uncertain {
			applied = mapping.No
		}
		if entry, ok := evidence.Entries[h.EndpointKey]; ok {
			if entry.Commit == mapping.No {
				applied = mapping.No
			}
			if decision.Eligible == "False" && !v.risky() && !evidence.Uncertain && entry.Runtime == mapping.Yes {
				runtime = mapping.Yes
			}
			if v.Phase == "Active" && applied == mapping.Yes && decision.Eligible == "True" && !v.risky() && !evidence.Uncertain &&
				h.Runtime == mapping.Yes && h.InvalidatedAt.IsZero() &&
				entry.Runtime == mapping.Yes && entry.CheckedAt.Equal(h.CheckedAt) {
				runtime = mapping.Yes
			}
		}
		x.Endpoints = append(x.Endpoints, api.EndpointResult{
			Address: h.Address.String(), EndpointVersion: h.EndpointVersion,
			Eligible: x.Eligible, ConfigSynced: x.ConfigSynced,
			Applied: truth(applied), RuntimeVerified: truth(runtime),
			LastAppliedAt: stamp(h.AppliedAt), LastCheckedAt: stamp(h.CheckedAt),
		})
	}

	return x
}
