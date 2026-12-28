package controller

import (
	"crypto/sha256"
	"fmt"

	"external-nat.clemon.icu/controller/internal/mapping"
)

func endpointName(c mapping.Candidate) string {
	m := c.Mapping
	b := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", m.TargetAddress, m.Protocol, m.TargetPort)))
	return fmt.Sprintf(claimPrefix+"%x", b[:28])
}

func (v *responsibility) unusedIndependent(s Snapshot) bool {
	if !s.Current || s.Policy == nil || v.Reservation != "Independent" || v.Op != nil || v.Base != "" || v.Version != "" || v.risky() {
		return false
	}
	return s.Policy.ReservationMode(v.Owner.Class) == "Cooperative"
}

func (db inventory) reservationModes() map[string]string {
	modes := make(map[string]string)
	for _, r := range db {
		for _, v := range r.Entries {
			modes[endpointName(v.Candidate)] = v.Reservation
		}
	}
	return modes
}
func (db inventory) share(c mapping.Candidate) (*responsibility, bool) {
	return db.checkShare(c, nil)
}

func (op *operation) origin() restoreOrigin {
	if op.RestoreOrigin != nil {
		return *op.RestoreOrigin
	}
	return restoreOrigin{Term: op.Term, Round: op.Round}
}

func sameRestoreRound(a, b *responsibility, f mapping.Facts) bool {
	return a != b && a.Owner.MappingUID == b.Owner.MappingUID && a.sameRestore(f) && b.sameRestore(f) &&
		a.Op.origin() == b.Op.origin() && a.restorable(f) && b.restorable(f)
}

func (db inventory) shareForWrite(entry *responsibility, f mapping.Facts) (*responsibility, bool) {
	return db.checkShare(entry.Candidate, func(other *responsibility) bool { return sameRestoreRound(other, entry, f) })
}

func (db inventory) checkShare(c mapping.Candidate, replay func(*responsibility) bool) (*responsibility, bool) {
	var ref *responsibility
	name := endpointName(c)
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Owner.MappingUID == c.Owner.MappingUID && v.Owner.ServiceUID != c.Owner.ServiceUID || affectsEndpoint(v, name) {
				return nil, false
			}
			// Prepared and withdrawn records are absent from planner priority.
			// They still own both keys until their journal handoff is complete.
			if v.Owner.GatewayUID == c.Owner.GatewayUID && v.Mapping.MappingID != c.Mapping.MappingID &&
				v.Mapping.Protocol == c.Mapping.Protocol && v.Mapping.ExternalPort == c.Mapping.ExternalPort &&
				v.Mapping.ExternalAddress == c.Mapping.ExternalAddress {
				return nil, false
			}
			if endpointName(v.Candidate) != name {
				continue
			}
			if v.Mapping.MappingID != c.Mapping.MappingID && v.Reservation == "Cooperative" &&
				(v.Creating || v.ReservationUID == "" || v.RequestID == "" || v.Intent != "Reserve" || !v.requestBound() || v.RenewID != "") {
				return nil, false
			}
			if v.Owner.GatewayUID == c.Owner.GatewayUID && v.Mapping.Mode != c.Mapping.Mode {
				return nil, false
			}
			if v.Owner.ServiceUID != c.Owner.ServiceUID || v.Owner.Class != c.Owner.Class || v.Reservation != c.Reservation || v.Cleaning || v.Invalidated || v.risky() || v.Mapping.MappingID != c.Mapping.MappingID && v.Op != nil && v.Op.Pending && (replay == nil || !replay(v)) {
				return nil, false
			}
			if ref != nil && !sameReservationIdentity(ref, v) {
				return nil, false
			}
			ref = v
		}
	}
	return ref, true
}
func sameReservationIdentity(a, b *responsibility) bool {
	return a.Reservation == b.Reservation && a.Owner.ServiceUID == b.Owner.ServiceUID &&
		a.Owner.Class == b.Owner.Class && a.Service == b.Service &&
		a.Mapping.TargetAddress == b.Mapping.TargetAddress && a.Mapping.TargetPort == b.Mapping.TargetPort &&
		a.Mapping.Protocol == b.Mapping.Protocol && a.Requester == b.Requester &&
		a.ReservationUID == b.ReservationUID && a.ReservationGeneration == b.ReservationGeneration &&
		a.RequestID == b.RequestID && a.RequestGeneration == b.RequestGeneration && a.Intent == b.Intent
}

func (db inventory) handoff(v *responsibility) (peers []*responsibility, safe bool) {
	name := endpointName(v.Candidate)
	for _, r := range db {
		for _, other := range r.Entries {
			if other == v {
				continue
			}
			if affectsEndpoint(other, name) {
				return nil, false
			}
			if endpointName(other.Candidate) != name {
				continue
			}
			// The other journal remains authoritative even if its gateway is
			// offline or its operation is pending. Never issue Release here.
			if other.Creating || other.Reservation == "Cooperative" && other.ReservationUID == "" || !sameReservationIdentity(other, v) {
				return nil, false
			}
			peers = append(peers, other)
		}
	}
	return peers, true
}
