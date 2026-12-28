package controller

import (
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// A decision may predate a journal, or survive a rejected Create without
// a logical result. Recheck its whole visible tuple against the current
// authorized choices before carrying over any device or Claim details.
type decisionSlot struct {
	index, externalPort, targetPort    int32
	family, protocol, external, target string
}

func slot(d api.Decision) decisionSlot {
	return decisionSlot{d.Index, d.ExternalPort, d.TargetPort, d.Family, d.Protocol, d.ExternalAddress, d.TargetAddress}
}

func filterStatus(r mapping.Request, rec *record) api.NATMappingStatus {
	old := r.App.Status
	if r.OverLimit || r.Reason == "CapacityExceeded" || old.Reason == "CapacityExceeded" {
		return filterLimited(r, rec)
	}
	s := old
	s.Decisions, s.Mappings = nil, nil
	rows := make(map[decisionSlot][]api.Decision, len(old.Decisions))
	for _, d := range old.Decisions {
		rows[slot(d)] = append(rows[slot(d)], d)
	}
	retained := make(map[string]int)
choices:
	for _, ch := range r.Choices {
		d := ch.Decision()
		// A local denial replaces all former members with the single
		// input-only slot.
		if len(ch.Options) == 0 {
			d.Eligible = "Unknown"
			if d.Reason == "Denied" || decisionOnly(d.Reason) {
				d.Eligible = "False"
			}
			if cleaning, ok := localCleaning(r, ch, rec); ok {
				d = cleaning
			}
			s.Decisions = append(s.Decisions, d)
			continue
		}

		// A resolved scope may have selected a single VIP after the
		// local pass. Only an exact option can justify those addresses.
		key := slot(d)
		if len(rows[key]) == 0 {
			for _, o := range ch.Options {
				key.external, key.target = o.Mapping.ExternalAddress, o.Mapping.TargetAddress
				if len(rows[key]) != 0 {
					break
				}
			}
		}
		if prior := rows[key]; len(prior) != 0 {
			row := prior[0]
			rows[key] = prior[1:]
			if row.MappingID == "" && row.ClaimName == "" && row.ClaimState == "" {
				s.Decisions = append(s.Decisions, row)
				continue
			}
			for _, o := range ch.Options {
				if id := o.Mapping.MappingID; id == row.MappingID {
					row, showResult := rec.statusEntry(id).journalDecision(row)
					if showResult {
						retained[id] = len(s.Decisions)
					}
					s.Decisions = append(s.Decisions, row)
					continue choices
				}
			}
		}
		if d, ok := localCleaning(r, ch, rec); ok {
			s.Decisions = append(s.Decisions, d)
		}
	}
	return filteredSummary(r, s, retained)
}

// Capacity projections can be in plan order or journal ID order. Check
// the old list in place against locally authorized identities. Anonymous
// cleanup may only survive up to the number of still authorized entries.
func filterLimited(r mapping.Request, rec *record) api.NATMappingStatus {
	s := r.App.Status
	s.Reason = "CapacityExceeded"
	s.Decisions, s.Mappings = nil, nil
	retained := make(map[string]int)
	cleaning := make(map[api.Decision]int)
	if rec != nil {
		for _, v := range rec.Entries {
			if !v.Cleaning && !v.Invalidated {
				continue
			}
			if ch, ok := rec.authorizedChoice(r, v); ok {
				cleaning[cleanupDecision(ch.Decision(), v.Invalidated)]++
			}
		}
	}
	for _, d := range r.App.Status.Decisions {
		if d.MappingID != "" {
			v := rec.statusEntry(d.MappingID)
			if v == nil {
				continue
			}
			ch, ok := rec.authorizedChoice(r, v)
			if !ok || int32(ch.Index) != d.Index {
				continue
			}
			var showResult bool
			d, showResult = v.journalDecision(d)
			if showResult {
				retained[d.MappingID] = len(s.Decisions)
			}
		}
		if d.MappingID == "" {
			if cleaning[d] == 0 {
				continue
			}
			cleaning[d]--
		}
		s.Decisions = append(s.Decisions, d)
	}
	// A previously selected DNAT can have expanded an otherwise single
	// Direct slot. Keep a settled width only if the currently authorized
	// choices still account for it. Never copy a withdrawn member count.
	if prev := s.Summary; r.CountLowerBound && len(r.Choices) > 0 && prev != nil && s.ObservedGeneration == r.App.Generation {
		width := prev.Listed + prev.Unexpanded
		low, high := capacityBounds(r, s.Decisions)
		if width == low || width == high {
			r.LogicalCount, r.CountLowerBound = width, prev.LowerBound
		} else {
			r.LogicalCount, r.CountLowerBound = low, low != high
		}
	}
	return filteredSummary(r, s, retained)
}

func filteredSummary(r mapping.Request, s api.NATMappingStatus, retained map[string]int) api.NATMappingStatus {
	old := r.App.Status
	changed := !slices.Equal(s.Decisions, old.Decisions)
	for _, m := range old.Mappings {
		i, ok := retained[m.MappingID]
		if !ok || s.Decisions[i].Index != m.Index {
			changed = true
			continue
		}
		// Carry only the old result, with any new journal restriction.
		// Never publish an old confirmation for a later pending operation.
		d := s.Decisions[i]
		if d.Eligible != "True" && (d.Eligible != m.Eligible || d.Reason != m.Reason) {
			changed = true
			m.Eligible, m.Reason = d.Eligible, d.Reason
			m.Endpoints = slices.Clone(m.Endpoints)
			for j := range m.Endpoints {
				ep := &m.Endpoints[j]
				ep.Eligible, ep.PreviouslyConfirmed = d.Eligible, false
				if ep.RuntimeVerified == "True" {
					ep.RuntimeVerified = "Unknown"
				}
				if d.Reason == "OperationUnknown" && ep.Applied == "True" {
					ep.Applied = "Unknown"
				}
			}
		}
		s.Mappings = append(s.Mappings, m)
	}
	limited := s.Reason == "CapacityExceeded"
	if changed {
		s.Reason = ""
		decisionEligibility(&s)
		if s.Eligible == "True" && old.Eligible != "True" {
			s.Eligible = "Unknown"
		}
	}
	if limited {
		s.Reason = "CapacityExceeded"
	} else if changed || int64(len(s.Decisions)) < r.LogicalCount || old.Summary == nil || old.Summary.State != "Ready" {
		// Removing an old failure must not promote the survivors to Ready
		// before management has observed the new set, even if only the
		// gateway's membership (not the application generation) changed.
		if assess(&s).State == "Ready" {
			s.Eligible, s.Reason = "Unknown", "PendingVerification"
		}
	}
	summarize(&s, r)
	return s
}
