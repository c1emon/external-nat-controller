package controller

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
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
	mappingReady(a, &s)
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

// Backfill a legacy display hint or follow a rename while the declaration
// is unambiguous. Never guess which of two different sources was original.
func (rec *record) rememberSources(r mapping.Request) {
	if r.App == nil || r.App.DeletionTimestamp != nil || r.Reason != "" || rec.secret == nil || len(rec.Entries) == 0 {
		return
	}
	unique := make(map[string]string)
	for _, ch := range r.Choices {
		for _, o := range ch.Options {
			id := o.Mapping.MappingID
			if prior, ok := unique[id]; ok && prior != o.Source {
				unique[id] = ""
			} else {
				unique[id] = o.Source
			}
		}
	}
	previous := make(map[*responsibility]string)
	for id, v := range rec.Entries {
		if source := unique[id]; source != "" && source != v.Source && !v.Cleaning {
			previous[v], v.Source = v.Source, source
		}
	}
	// Attribution is optional. Preserve space for withdrawal and evidence.
	if len(previous) != 0 && !fits(r.App, rec, 0) {
		for v, source := range previous {
			v.Source = source
		}
	}
}

// Best effort before any management request. A failed status update must
// never discard the cleanup decision or postpone an independently safe delete.
func (c *cycle) invalidate(ctx context.Context) {
	for _, q := range c.input.Requests {
		a := q.App
		if a.DeletionTimestamp == nil && a.Status.Summary == nil && len(a.Status.Mappings) == 0 && len(a.Status.Decisions) == 0 && len(a.Status.CleanupReviews) == 0 {
			continue
		}
		reason := unavailableReason(q)
		rec := c.db[string(a.UID)]
		var next api.NATMappingStatus
		if reason != "" && (reason != "CapacityExceeded" || a.DeletionTimestamp != nil) {
			next = inactiveStatus(q, reason, rec)
			summarize(&next, q)
		} else {
			next = filterStatus(q, rec)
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

func decisionOnly(reason string) bool {
	switch reason {
	case "Conflict", "Withdrawn", "Duplicate", "UnsupportedFeature", "NoMatchingMode",
		"FirewallGroupForbidden", "FirewallPortMismatch", "FirewallAddressIneligible":
		return true
	}
	return false
}

// Projection uses only this request's authorized plan and display facts.
func projectStatus(r mapping.Request, plans []mapping.Plan, db inventory, f mapping.Facts, current bool, reservations map[string]reservationStatus) api.NATMappingStatus {
	rec := db[string(r.App.UID)]
	if reason := unavailableReason(r); reason != "" {
		if reason == "CapacityExceeded" && r.App.DeletionTimestamp == nil {
			return retainedStatus(r, rec, f)
		}
		return inactiveStatus(r, reason, rec)
	}
	s := api.NATMappingStatus{ObservedGeneration: r.App.Generation, Eligible: "Unknown"}
	for _, p := range plans {
		d, choice, ok := p.DecisionFor(r)
		if !ok || r.OverLimit && (rec == nil || rec.Entries[p.Mapping.MappingID] == nil) {
			continue
		}
		s.Decisions = append(s.Decisions, d)
		decision := &s.Decisions[len(s.Decisions)-1]
		decision.Eligible = "Unknown"
		switch {
		case d.Reason == "WaitingVIP" && cleaningChoice(r, choice, rec):
			*decision = api.Decision{Index: d.Index, Family: d.Family, Protocol: d.Protocol, Reason: "Cleaning", Eligible: "False"}
			continue
		case p.Reason == "Denied":
			decision.Eligible = "False"
			if rec == nil || rec.Entries[p.Mapping.MappingID] == nil || f.Decisions[p.Mapping.MappingID] != "Deny" {
				continue
			}
			decision.Reason = "LocalDenied"
		case p.Reason == "UnsupportedProfile":
			// A lost capability blocks writes but does not establish absence.
			decision.Eligible = "False"
		case decisionOnly(p.Reason):
			decision.Eligible = "False"
			continue
		}
		m := p.Mapping
		reservation, observed := reservations[m.MappingID]
		if prior := reservation.priorMode; prior != "" && prior != p.Reservation && p.Reservation != "" {
			decision.ReservationMode = prior
			decision.DesiredMode = p.Reservation
			decision.Reason = "ReservationModeChangePending"
		}
		if rec == nil || rec.Entries[m.MappingID] == nil {
			if reservation.reason != "" && decision.DesiredMode == "" {
				decision.Reason = reservation.reason
			}
			continue
		}
		v := rec.Entries[m.MappingID]
		decision.MappingID = m.MappingID
		decision.ReservationMode = v.Reservation
		if v.Reservation == "Cooperative" && v.ReservationUID != "" {
			decision.ClaimName = endpointName(v.Candidate)
			decision.ClaimState = "Unknown"
			switch {
			case v.Invalidated:
				decision.ClaimState = "Invalidated"
			case v.Intent == "Release":
				decision.ClaimState = "Releasing"
			case observed && reservation.reason == "" && !v.Cleaning:
				decision.ClaimState = "Reserved"
			case reservation.reason == "ClaimPending":
				decision.ClaimState = "Pending"
			case strings.HasPrefix(reservation.reason, "ClaimRejected"):
				decision.ClaimState = "Rejected"
			}
		}
		if v.Cleaning || v.Invalidated {
			*decision = api.Decision{Index: d.Index, Family: d.Family, Protocol: d.Protocol, Reason: "Cleaning", Eligible: "False"}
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
		reason := reservation.reason
		ready := observed && reason == "" && eligible(r, v, f, plans, current)
		if ready {
			decision.Eligible = "True"
		}
		v.projectReason(decision, f)
		if reservation.showReason && decision.DesiredMode == "" && p.Reason != "Denied" {
			decision.Reason = reason
			if strings.HasPrefix(reason, "ClaimRejected") || reason == "ClaimInvalidated" {
				decision.Eligible = "False"
			}
		}
		x := v.mappingResult(p, f, *decision)
		decision.Reason = x.Reason
		s.Mappings = append(s.Mappings, x)
	}
	decisionEligibility(&s)
	return s
}

func decisionEligibility(s *api.NATMappingStatus) {
	s.Eligible = "Unknown"
	if len(s.Decisions) == 1 {
		s.Eligible = s.Decisions[0].Eligible
		if s.Decisions[0].Reason == "Cleaning" || s.Decisions[0].Reason == "ClaimInvalidated" {
			s.Reason = s.Decisions[0].Reason
		}
	}
}

func (v *responsibility) mappingResult(p mapping.Plan, f mapping.Facts, decision api.Decision) api.MappingResult {
	m := p.Mapping
	prior := v.prior()
	evidence := mapping.Inspect(prior.Intent, f.Observation, &prior.Evidence)
	x := api.MappingResult{
		Index: decision.Index, MappingID: m.MappingID, MappingVersion: v.Version, Group: v.Group, ExternalAddress: m.ExternalAddress,
		Family: m.Family, Mode: m.Mode, Protocol: m.Protocol, ExternalPort: int32(m.ExternalPort),
		TargetAddress: m.TargetAddress, TargetPort: int32(m.TargetPort),
		Reason: decision.Reason, Eligible: decision.Eligible, ConfigSynced: truth(evidence.Accepted),
	}
	if v.Base == "" || v.Version == "" && evidence.Accepted == mapping.Yes {
		x.ConfigSynced = "Unknown"
	}
	// Only this declaration, revision and address may contribute a waiting
	// entry. Never join interface candidates or a previous endpoint version.
	if x.ConfigSynced == "True" && !f.InvalidatedRead &&
		f.Observation.Revision != nil && *f.Observation.Revision == f.Revision && evidence.Phase == "Active" {
		for _, d := range f.Observation.Mappings {
			if d.Mapping.MappingID != m.MappingID || d.MappingVersion != v.Version || d.BaseRevision != v.Base {
				continue
			}
			for _, w := range d.Waiting {
				if m.AddressType == "Dynamic" || gateway.ParseAddress(w.Address) != gateway.ParseAddress(m.ExternalAddress) {
					continue
				}
				reason := "Unknown"
				switch w.Reason {
				case "WaitingForAddress", "Stabilizing", "CapacityExceeded", "EntryConflict", "LinkDown", "AdminConflict":
					reason = w.Reason
				}
				x.Waiting = append(x.Waiting, api.WaitingEntry{Address: m.ExternalAddress, Reason: reason})
			}
		}
	}
	if x.Reason == "Existing" {
		switch {
		case evidence.Accepted == mapping.No && v.Version != "":
			x.Reason = "DeclarationMissing"
		case evidence.Accepted == mapping.Yes && evidence.Uncertain || v.risky():
			x.Reason = "PendingVerification"
		case len(x.Waiting) > 0:
			x.Reason = x.Waiting[0].Reason
		}
	}
	if len(x.Waiting) > 0 {
		return x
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

	return x
}

// No choice list survived the expansion or byte budget. Revalidate the
// concrete identity of every retained item, never use prior public rows as
// authority and never infer new eligibility from historical evidence.
func retainedStatus(r mapping.Request, rec *record, f mapping.Facts) api.NATMappingStatus {
	s := unavailableStatus(r.App, "CapacityExceeded", rec)
	if rec == nil {
		return s
	}
	ids := make([]string, 0, len(rec.Entries))
	for id := range rec.Entries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		v := rec.Entries[id]
		c, ok := r.AuthorizedChoice(v.Candidate)
		if !ok {
			continue
		}
		d := api.Decision{Index: int32(c.Index), MappingID: id, Family: c.Family, Protocol: c.Protocol,
			TargetAddress: c.TargetAddress, ExternalAddress: c.ExternalAddress, ExternalPort: int32(c.ExternalPort), TargetPort: int32(c.TargetPort),
			Eligible: "Unknown", ReservationMode: v.Reservation, Reason: "CapacityExceeded"}
		if v.Cleaning || v.Invalidated {
			d.Eligible, d.Reason = "False", "Cleaning"
		} else {
			v.projectReason(&d, f)
			s.Mappings = append(s.Mappings, v.mappingResult(mapping.Plan{Candidate: v.Candidate}, f, d))
		}
		s.Decisions = append(s.Decisions, d)
	}
	return s
}
