package controller

import (
	"net/netip"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// A partial or legacy inventory may contain keys above CompleteThrough.
// On overflow each confirmed exit replaces one larger, persisted row.
type compactedExit struct {
	Address netip.Addr
	Version string
}

func (v *responsibility) restoreEvidence() (mapping.Evidence, bool) {
	e, ok := mapping.RestoreHistory(v.intent(), v.History)
	e.CompleteThrough = v.CompleteThrough
	if !ok || len(v.CompactedExits) == 0 {
		return e, ok
	}
	if v.Mapping.AddressType != "Dynamic" || v.Version == "" || v.Withdrawn {
		return mapping.Evidence{}, false
	}
	e.CompactedExits = make(map[mapping.EndpointKey]bool, len(v.CompactedExits))
	for _, x := range v.CompactedExits {
		k := mapping.EndpointKey{MappingID: v.Mapping.MappingID, MappingVersion: v.Version, Address: x.Address, EndpointVersion: x.Version}
		if !x.Address.IsValid() || x.Address.Zone() != "" || x.Address.Is4In6() || x.Address.Is4() != (v.Mapping.Family == "IPv4") ||
			!gateway.ValidVersion(x.Version) || gateway.Compare(x.Version, v.Version) < 0 ||
			gateway.Compare(x.Version, v.CompleteThrough) <= 0 || gateway.Compare(x.Version, v.EndpointVersion) > 0 || e.CompactedExits[k] {
			return mapping.Evidence{}, false
		}
		e.CompactedExits[k] = true
	}
	for _, h := range v.History {
		if e.CompactedExits[h.EndpointKey] {
			return mapping.Evidence{}, false
		}
	}
	return e, true
}

// Autonomous address changes can outgrow the journal after admission.
// Preserve the pre-read evidence, the highest attempted version, all
// operation/Claim fences and a conservative bound on contrary readings.
// Never save or publish an arbitrary prefix of the new endpoint set.
func (r *record) reserveCleanup() error {
	if r.Format != 3 {
		return nil
	}
	if err := recordCapacity(r, r.cleanupReserve()); err != errCapacity {
		return err
	}
	previous, err := decode(r.secret)
	if err != nil {
		return err
	}
	for id, v := range r.Entries {
		v.compactProvisional()
		if v.Mapping.AddressType != "Dynamic" || len(v.History) == 0 || v.Withdrawn {
			continue
		}
		var through time.Time
		// The preceding Secret may still hold this fence on the pending
		// operation if acceptance and a second overflow occur together.
		if v.EvidenceGap != nil {
			through = *v.EvidenceGap
		}
		retained := make(map[mapping.EndpointKey]bool, len(v.History))
		for _, h := range v.History {
			retained[h.EndpointKey] = true
			if h.InvalidatedAt.After(through) {
				through = h.InvalidatedAt
			}
		}
		v.History = nil
		// The new keys do not fit, so they cannot be fenced out on
		// recovery. Preserve the old inventory minus confirmed exits.
		v.CompleteThrough = ""
		v.CompactedExits = nil
		if old := previous.Entries[id]; old != nil && old.Version == v.Version {
			v.CompleteThrough = old.CompleteThrough
			v.CompactedExits = old.CompactedExits
			for _, h := range old.History {
				if retained[h.EndpointKey] {
					v.History = append(v.History, h)
				} else if gateway.Compare(h.EndpointVersion, old.CompleteThrough) > 0 {
					v.CompactedExits = append(v.CompactedExits, compactedExit{h.Address, h.EndpointVersion})
				}
			}
			if old.EvidenceGap != nil && old.EvidenceGap.After(through) {
				through = *old.EvidenceGap
			}
		}
		v.EvidenceGap = &through
		v.expireReview()
	}
	return recordCapacity(r, resultReserve)
}
