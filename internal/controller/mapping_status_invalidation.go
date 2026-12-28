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
	retained := make(map[string]int32)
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
			if cleaningChoice(r, ch, rec) {
				d = api.Decision{Index: d.Index, Family: d.Family, Protocol: d.Protocol, Reason: "Cleaning", Eligible: "False"}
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
					if rec != nil && rec.Entries[id] != nil && rec.Entries[id].Cleaning {
						break
					}
					retained[id] = d.Index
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

func localCleaning(r mapping.Request, ch mapping.Choice, rec *record) (api.Decision, bool) {
	if !cleaningChoice(r, ch, rec) {
		return api.Decision{}, false
	}
	d := api.Decision{Index: int32(ch.Index), Family: ch.Family, Protocol: ch.Protocol, Reason: "Cleaning", Eligible: "False"}
	for _, o := range ch.Options {
		if v := rec.Entries[o.Mapping.MappingID]; v != nil && v.Invalidated {
			d.Reason = "ClaimInvalidated"
		}
	}
	return d, true
}

// Capacity projections can be in plan order or journal ID order. Check
// the old list in place against locally authorized identities. The
// planner publishes anonymous cleaning rows, the bounded fallback emits
// the ID and its authorized tuple even while cleaning.
func filterLimited(r mapping.Request, rec *record) api.NATMappingStatus {
	s := r.App.Status
	s.Reason = "CapacityExceeded"
	s.Decisions, s.Mappings = nil, nil
	retained := make(map[string]int32)
	cleaning := make(map[api.Decision]int)
	for _, ch := range r.Choices {
		if d, ok := localCleaning(r, ch, rec); ok {
			cleaning[d]++
		}
	}
	for _, d := range r.App.Status.Decisions {
		if cleaning[d] > 0 {
			cleaning[d]--
			s.Decisions = append(s.Decisions, d)
			continue
		}
		if rec == nil || rec.Entries[d.MappingID] == nil {
			continue
		}
		v := rec.Entries[d.MappingID]
		ch, ok := r.AuthorizedChoice(v.Candidate)
		if !ok || int32(ch.Index) != d.Index {
			continue
		}
		if v.Cleaning || v.Invalidated {
			d = ch.Decision()
			d.MappingID, d.ReservationMode = v.Mapping.MappingID, v.Reservation
			d.Reason, d.Eligible = "Cleaning", "False"
		} else {
			retained[d.MappingID] = d.Index
		}
		s.Decisions = append(s.Decisions, d)
	}
	// A previously selected DNAT can have expanded an otherwise single
	// Direct slot. Keep a settled width only if the currently authorized
	// choices still account for it. Never copy a withdrawn member count.
	if prev := s.Summary; r.CountLowerBound && len(r.Choices) > 0 && prev != nil && s.ObservedGeneration == r.App.Generation {
		width := prev.Listed + prev.Unexpanded
		low, high := r.CapacityBounds(s.Decisions)
		if width == low || width == high {
			r.LogicalCount, r.CountLowerBound = width, prev.LowerBound
		} else {
			r.LogicalCount, r.CountLowerBound = low, low != high
		}
	}
	return filteredSummary(r, s, retained)
}

func filteredSummary(r mapping.Request, s api.NATMappingStatus, retained map[string]int32) api.NATMappingStatus {
	old := r.App.Status
	for _, m := range old.Mappings {
		if index, ok := retained[m.MappingID]; ok && index == m.Index {
			s.Mappings = append(s.Mappings, m)
		}
	}
	changed := !slices.Equal(s.Decisions, old.Decisions) || len(s.Mappings) != len(old.Mappings)
	limited := s.Reason == "CapacityExceeded"
	if changed {
		s.Reason = ""
		decisionEligibility(&s)
	}
	if limited {
		s.Reason = "CapacityExceeded"
	} else if changed || int64(len(s.Decisions)) < r.LogicalCount {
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
