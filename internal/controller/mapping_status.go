package controller

import (
	"context"
	"iter"
	"reflect"
	"slices"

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
	e.mappingEvents(next, a.Status)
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
	rec.limitProjection(r.App, &s)
	decisionEligibility(&s)
	if r.OverLimit || r.Reason == "CapacityExceeded" {
		s.Reason = "CapacityExceeded"
	}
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
