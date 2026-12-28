package controller

import (
	"context"
	"iter"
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

func (rec *record) statusEntry(id string) *responsibility {
	if rec == nil || id == "" {
		return nil
	}
	return rec.Entries[id]
}

// Only resolved, authorized choices may expose progress. In particular,
// never reconstruct indices from old public status or journal iteration order.
func localCleaning(r mapping.Request, ch mapping.Choice, rec *record) (api.Decision, bool) {
	if rec == nil || r.Reason != "" {
		return api.Decision{}, false
	}
	cleaning := false
	for _, o := range ch.Options {
		if v := rec.statusEntry(o.Mapping.MappingID); v != nil {
			if v.Invalidated {
				return cleanupDecision(ch.Decision(), true), true
			}
			cleaning = cleaning || v.Cleaning
		}
	}
	if ch.Reason == "WaitingVIP" {
		for _, v := range rec.Entries {
			if v.Cleaning && ch.MissingTarget(r.Gateway, v.Candidate) {
				cleaning = true
				break
			}
		}
	}
	return cleanupDecision(ch.Decision(), false), cleaning
}

func inactiveStatus(r mapping.Request, reason string, rec *record) api.NATMappingStatus {
	s := unavailableStatus(r.App, reason, rec)
	if r.Reason == "" && (reason == "Withdrawn" || reason == "Cleaning") {
		for _, ch := range r.Choices {
			if d, ok := localCleaning(r, ch, rec); ok {
				s.Decisions = append(s.Decisions, d)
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

// A row is visible through the authorized plan, or through a retained
// identity rechecked against the current request. Only a plan can grant
// eligibility. Do not reconstruct truncated choices or read old status.
type statusRow struct {
	decision api.Decision
	plan     *mapping.Plan
	entry    *responsibility
}

func visibleRows(q mapping.RequestPlan, rec *record) iter.Seq[statusRow] {
	return func(yield func(statusRow) bool) {
		r := q.Request
		limited := r.OverLimit || r.Reason == "CapacityExceeded"
		ambiguous := map[string]int{}
		for i := range q.Rows {
			p := &q.Rows[i]
			d, ch, ok := p.DecisionFor(r)
			if !ok {
				continue
			}
			id := p.Mapping.MappingID
			v := rec.statusEntry(id)
			if limited && (v == nil || q.ByID[id] != p) {
				if p.Reason == "AmbiguousVIP" {
					for _, o := range ch.Options {
						if id := o.Mapping.MappingID; rec.statusEntry(id) != nil {
							ambiguous[id] = ch.Index
						}
					}
				}
				continue
			}
			if d.Reason == "WaitingVIP" {
				if cleaning, ok := localCleaning(r, ch, rec); ok {
					d = cleaning
				}
			}
			if !yield(statusRow{decision: d, plan: p, entry: v}) {
				return
			}
		}

		// A bounded plan can lack an ID even with choices, e.g. after
		// another VIP appears or when a check is unavailable. Recheck
		// only journal entries not represented by a unique plan row.
		if !limited || rec == nil {
			return
		}
		var missing []string
		for id := range rec.Entries {
			if r.Reason != "" || q.ByID[id] == nil {
				missing = append(missing, id)
			}
		}
		slices.Sort(missing)
		for _, id := range missing {
			v := rec.Entries[id]
			ch, ok := rec.authorizedChoice(r, v)
			if !ok {
				continue
			}
			d := ch.Decision()
			d.Reason = "CapacityExceeded"
			if i, ok := ambiguous[id]; ok && i == ch.Index {
				d.Reason = "AmbiguousVIP"
			} else if v.Version != "" {
				d.Reason = "Existing"
			}
			if !yield(statusRow{decision: d, entry: v}) {
				return
			}
		}
	}
}

func projectStatus(q mapping.RequestPlan, db inventory, f mapping.Facts, current bool, lookup reservationLookup) api.NATMappingStatus {
	r := q.Request
	rec := db[string(r.App.UID)]
	if reason := unavailableReason(r); reason != "" && (reason != "CapacityExceeded" || r.App.DeletionTimestamp != nil) {
		return inactiveStatus(r, reason, rec)
	}
	s := api.NATMappingStatus{ObservedGeneration: r.App.Generation}
	for row := range visibleRows(q, rec) {
		d, result := row.project(q, f, current, lookup)
		s.Decisions = append(s.Decisions, d)
		if result != nil {
			s.Mappings = append(s.Mappings, *result)
		}
	}
	decisionEligibility(&s)
	if r.OverLimit || r.Reason == "CapacityExceeded" {
		s.Reason = "CapacityExceeded"
	}
	return s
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
	d.Reason = result.Reason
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

func decisionEligibility(s *api.NATMappingStatus) {
	s.Eligible = "Unknown"
	if len(s.Decisions) == 1 {
		s.Eligible = s.Decisions[0].Eligible
		if s.Decisions[0].Reason == "Cleaning" || s.Decisions[0].Reason == "ClaimInvalidated" {
			s.Reason = s.Decisions[0].Reason
		}
	}
}

func (v *responsibility) mappingResult(f mapping.Facts, decision api.Decision) api.MappingResult {
	m := v.Mapping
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
