package mapping

import (
	"net/netip"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
)

type socket struct {
	address  netip.Addr
	protocol string
	port     uint16
}

// A dynamic declaration reserves its group's listener even while it has
// no addresses. The gateway arbitrates actual IP collisions as addresses change.
type listener struct {
	socket
	groupID, family string
}

func externalKey(c Candidate) listener {
	m := c.Mapping
	key := listener{socket: socket{gateway.ParseAddress(m.ExternalAddress), m.Protocol, m.ExternalPort}}
	if m.AddressType == "Dynamic" {
		key.groupID, key.family = c.Owner.GroupID, m.Family
	}
	return key
}

// SameListener compares candidates on the same gateway. A device-only
// declaration lacks a group identity and cannot prove disjoint ownership.
func SameListener(a, b Candidate) bool {
	x, y := externalKey(a), externalKey(b)
	return x.socket == y.socket && x.family == y.family && (x.groupID == y.groupID || x.groupID == "" || y.groupID == "")
}

func targetKey(m gateway.Mapping) socket {
	return socket{gateway.ParseAddress(m.TargetAddress), m.Protocol, m.TargetPort}
}

func collision(a, b Candidate) bool {
	return SameListener(a, b) || sameTarget(a.Mapping, b.Mapping)
}

func sameTarget(a, b gateway.Mapping) bool {
	return targetKey(a) == targetKey(b)
}

// Each set belongs to one gateway and one internal endpoint. Compare the
// complete set with a single profile. Pairwise checks alone would admit
// the corner of a mixed three-entry request under Addresses plus Ports.
type sharing struct {
	first                 Candidate
	n                     int
	addresses, ports      bool
	incompatible, blocked bool
	claimUID              string
}

func (s *sharing) include(c Candidate) {
	s.n++
	if s.n == 1 {
		s.first = c
		return
	}
	a, b := s.first, c
	x, y := a.Mapping, b.Mapping
	if a.Owner.ServiceUID == "" || a.Owner.ServiceUID != b.Owner.ServiceUID || a.Owner.Class != b.Owner.Class ||
		a.Owner.GatewayUID == "" || a.Owner.GatewayUID != b.Owner.GatewayUID ||
		a.Reservation == "" || a.Reservation != b.Reservation ||
		x.Mode != "DNAT" || y.Mode != "DNAT" || x.AddressType != y.AddressType ||
		x.AddressType == "Dynamic" && (a.Owner.GroupID == "" || a.Owner.GroupID != b.Owner.GroupID) ||
		x.Interface != y.Interface || x.Family != y.Family || !sameTarget(x, y) {
		s.incompatible = true
	}
	s.addresses = s.addresses || !sameAddress(x.ExternalAddress, y.ExternalAddress)
	s.ports = s.ports || x.ExternalPort != y.ExternalPort
}

func (s sharing) allowed(cap gateway.Capabilities) bool {
	if s.n < 2 {
		return true
	}
	if s.incompatible || !s.addresses && !s.ports {
		return false
	}
	kind := "Combined"
	if !s.addresses {
		kind = "Ports"
	} else if !s.ports {
		kind = "Addresses"
	}
	for _, p := range cap.Profiles {
		if p.Matches(s.first.Mapping) && (slices.Contains(p.MultipleExternalEntries, kind) || slices.Contains(p.MultipleExternalEntries, "Combined")) {
			return true
		}
	}
	return false
}

func shareSupported(a, b Candidate, cap gateway.Capabilities) bool {
	var s sharing
	s.include(a)
	s.include(b)
	return s.allowed(cap)
}

func (a *planner) recordHolder(c Candidate, uid string, blocked bool) {
	key := targetKey(c.Mapping)
	s := a.shared[key]
	s.include(c)
	s.blocked = s.blocked || blocked
	if c.Reservation == "Cooperative" {
		if uid == "" || s.claimUID != "" && uid != s.claimUID {
			s.incompatible = true
		}
		s.claimUID = uid
	}
	a.shared[key] = s
}

// Public sockets are always exclusive. A pending operation, cleanup or
// unknown owner also prevents expansion of the same internal endpoint.
func (a *planner) conflictsWithHeld(c, h Candidate) bool {
	if SameListener(c, h) {
		return true
	}
	if !sameTarget(c.Mapping, h.Mapping) {
		return false
	}
	s := a.shared[targetKey(c.Mapping)]
	if a.old[c.Mapping.MappingID] == nil {
		if s.blocked {
			return true
		}
		s.include(c)
	}
	return !s.allowed(a.in.Facts.Capabilities)
}

// Missing fields are wildcards when bounding an unverified deviation.
func deviationConflict(d gateway.Deviation, m gateway.Mapping) bool {
	if d.Withdrawal == "Verified" || d.Protocol != nil && *d.Protocol != m.Protocol {
		return false
	}
	return (d.Address == nil || sameAddress(*d.Address, m.ExternalAddress)) && (d.ExternalPort == nil || *d.ExternalPort == m.ExternalPort) ||
		(d.TargetAddress == nil || sameAddress(*d.TargetAddress, m.TargetAddress)) && (d.TargetPort == nil || *d.TargetPort == m.TargetPort)
}

// A possible Direct contender has no group. Its VIP and port must be
// identical on both sides, so either known tuple can bound the unknowns.
func (t selectedTarget) couldDirect(spec api.NATGatewaySpec, address string, port uint16) bool {
	a := &t.dnat
	ip := gateway.ParseAddress(address)
	if t.family != "IPv6" || a.VIP.IsValid() && a.VIP != ip ||
		a.External != 0 && a.External != port || a.Service != 0 && a.Service != port {
		return false
	}
	a.External, a.Service = port, port
	if t.directBlock(ip) != "" {
		return false
	}
	p := t.permissions(spec, ip)
	return p.mode == "Firewall" && p.firewall == Allowed
}

func (in Input) uncertainConflict(v Candidate) bool {
	m := v.Mapping
	for _, d := range in.Facts.Observation.Mappings {
		for _, dev := range d.Deviations {
			if deviationConflict(dev, m) {
				return true
			}
		}
	}
	for _, risk := range in.Facts.Observation.Risks {
		if risk.Scope == "Gateway" || slices.Contains(risk.MappingIDs, m.MappingID) {
			return true
		}
		for _, dev := range risk.Deviations {
			if deviationConflict(dev, m) {
				return true
			}
		}
		if len(risk.Deviations) == 0 {
			for _, id := range risk.MappingIDs {
				if !slices.ContainsFunc(in.Facts.Observation.Mappings, func(d gateway.Declaration) bool { return d.Mapping.MappingID == id }) {
					return true
				}
			}
		}
	}
	for _, r := range in.Requests {
		if r.Reason != "ServiceUnknown" && r.Reason != "DependencyUnknown" {
			continue
		}
		if r.App.DeletionTimestamp != nil {
			continue
		}
		if r.Reason == "DependencyUnknown" {
			return true
		}
		for _, g := range r.App.Spec.Mappings {
			d := parseSelectors(g, r.Policy, nil)
			if !d.includesProtocol(m.Protocol) || d.mismatchedPorts() {
				continue
			}
			for pair := range d.touching(m.TargetPort, m.ExternalPort) {
				for f, vip := range pair.targets() {
					if string(f) != m.Family {
						continue
					}
					t := pair.target(r.App.Namespace, in.Gateway.Spec, f, vip, m.Protocol)
					if t.couldDirect(in.Gateway.Spec, m.ExternalAddress, m.ExternalPort) || t.couldDirect(in.Gateway.Spec, m.TargetAddress, m.TargetPort) {
						return true
					}
					access := t.permissions(in.Gateway.Spec, vip)
					if t.group.Name == "" || vip.IsValid() && access.mode != "DNAT" || access.dnat == Excluded {
						continue
					}
					a := t.dnat
					member := hasAddress(t.group.Addresses, m.ExternalAddress)
					if t.group.Mode == "Dynamic" && m.AddressType == "Dynamic" {
						id := lookupGroupID(in.Gateway, t.group.Name)
						member = id == "" || id == v.Owner.GroupID
					}
					external := (a.External == 0 || a.External == m.ExternalPort) && member
					target := gateway.ParseAddress(m.TargetAddress)
					if external || (a.Service == 0 || a.Service == m.TargetPort) && (!vip.IsValid() || vip == target) && EntryMode(in.Gateway.Spec, target) == "DNAT" && t.permissions(in.Gateway.Spec, target).dnat != Excluded {
						return true
					}
				}
			}
		}
	}
	return false
}
