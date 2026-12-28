package mapping

import (
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
)

func collision(a, b gateway.Mapping) bool {
	return a.Protocol == b.Protocol && (a.ExternalPort == b.ExternalPort && sameAddress(a.ExternalAddress, b.ExternalAddress) || a.TargetPort == b.TargetPort && sameAddress(a.TargetAddress, b.TargetAddress))
}

func sameTarget(a, b gateway.Mapping) bool {
	return a.TargetPort == b.TargetPort && a.Protocol == b.Protocol && sameAddress(a.TargetAddress, b.TargetAddress)
}

func shareSupported(a, b Candidate, c gateway.Capabilities) bool {
	x, y := a.Mapping, b.Mapping
	if !sameTarget(x, y) || a.Owner.ServiceUID != b.Owner.ServiceUID {
		return false
	}
	kind := "Combined"
	if sameAddress(x.ExternalAddress, y.ExternalAddress) {
		if x.ExternalPort == y.ExternalPort {
			return false
		}
		kind = "Ports"
	} else if x.ExternalPort == y.ExternalPort {
		kind = "Addresses"
	}
	for _, p := range c.Profiles {
		if p.Matches(x) && p.Matches(y) && slices.Contains(p.MultipleExternalEntries, kind) {
			return true
		}
	}
	return false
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
					external := (a.External == 0 || a.External == m.ExternalPort) && hasAddress(t.group.Addresses, m.ExternalAddress)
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
