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
			if len(g.Protocols) > 0 && !slices.Contains(g.Protocols, api.Protocol(m.Protocol)) {
				continue
			}
			group := Group(in.Gateway.Spec, g, api.Family(m.Family))
			if group.Name == "" {
				continue
			}
			a := Access{Namespace: r.App.Namespace, Protocol: m.Protocol, Mode: "DNAT", Group: string(group.Name)}
			if g.ServicePorts != nil {
				if n, p, _ := Ports(g.ServicePorts.String()); n == 1 {
					a.Service = p
				}
			}
			if g.ExternalPorts == nil {
				a.External = a.Service
			} else if n, p, _ := Ports(g.ExternalPorts.String()); n == 1 {
				a.External = p
			}
			external := (a.External == 0 || a.External == m.ExternalPort) && hasAddress(group.Addresses, m.ExternalAddress)
			target := gateway.ParseAddress(m.TargetAddress)
			for family, vip := range PossibleTargets(g, r.Policy) {
				if string(family) != m.Family || vip.IsValid() && EntryMode(in.Gateway.Spec, vip) != a.Mode {
					continue
				}
				a.VIP = vip
				if a.Match(in.Gateway.Spec.Policies) == Excluded {
					continue
				}
				if external || (a.Service == 0 || a.Service == m.TargetPort) && (!vip.IsValid() || vip == target) {
					return true
				}
			}
		}
	}
	return false
}
