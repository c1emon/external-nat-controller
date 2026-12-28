package controller

import "time"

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
		for _, h := range v.History {
			if h.InvalidatedAt.After(through) {
				through = h.InvalidatedAt
			}
		}
		v.History = nil
		if old := previous.Entries[id]; old != nil && old.Version == v.Version {
			v.History = old.History
			if old.EvidenceGap != nil && old.EvidenceGap.After(through) {
				through = *old.EvidenceGap
			}
		}
		v.EvidenceGap = &through
		v.expireReview()
	}
	return recordCapacity(r, resultReserve)
}
