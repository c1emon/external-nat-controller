package mapping

import (
	"net/netip"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
)

// Invalidate only on independent local evidence. A denied check, empty
// observation, ambiguity or a stopped device entry never revokes ownership.
func (in Input) invalid(r Request, old Prior) string {
	if old.Cleaning {
		return "Cleaning"
	}
	if r.App == nil || r.App.DeletionTimestamp != nil {
		return "Withdrawn"
	}
	if r.Reason == "ReferenceDenied" || r.Reason == "WaitingService" || r.Reason == "NotLoadBalancer" {
		return r.Reason
	}
	// ServiceUnknown follows successful validation of the current spec.
	// Only withdraw if every group independently excludes this old slot.
	if r.Reason == "ServiceUnknown" && !slices.ContainsFunc(r.App.Spec.Mappings, func(g api.MappingGroup) bool {
		return parseSelectors(g, r.Policy, nil).couldCover(r, old)
	}) {
		return "Replaced"
	}
	m := old.Mapping
	g := in.Gateway
	if g != nil {
		vip, _ := netip.ParseAddr(m.TargetAddress)
		if EntryMode(g.Spec, vip) != m.Mode {
			return "ModeChanged"
		}
		group := ""
		if m.Mode == "DNAT" {
			for _, id := range g.Status.ExternalIPGroups {
				if id.GroupID == old.Owner.GroupID {
					group = string(id.Name)
				}
			}
			if group == "" {
				for _, declared := range g.Spec.ExternalIPGroups {
					if declared.Name == old.Group || old.Group == "" {
						return ""
					}
				}
				return "GroupRemoved"
			}
		}
		a := Access{r.App.Namespace, m.Protocol, m.Mode, group, vip, m.ExternalPort, m.TargetPort}
		if a.Match(g.Spec.Policies) != Allowed {
			return "Revoked"
		}
		if m.Mode == "DNAT" {
			for _, v := range g.Spec.ExternalIPGroups {
				if string(v.Name) == group && v.Mode != "Dynamic" && !hasAddress(v.Addresses, m.ExternalAddress) {
					return "MemberRemoved"
				}
			}
		}
	}
	if svc := r.Service; svc != nil {
		class := ""
		if svc.Spec.LoadBalancerClass != nil {
			class = *svc.Spec.LoadBalancerClass
		}
		if string(svc.UID) != old.Owner.ServiceUID || class != old.Owner.Class {
			return "ServiceChanged"
		}
		found := false
		for _, ip := range svc.Status.LoadBalancer.Ingress {
			if sameAddress(ip.IP, m.TargetAddress) {
				found = true
			}
		}
		if !found {
			return "TargetRemoved"
		}
		if !hasServicePort(svc, m.TargetPort, m.Protocol) {
			return "PortRemoved"
		}
	}
	if r.Reason != "" || len(r.Choices) == 0 {
		return ""
	}
	for _, c := range r.Choices {
		for _, v := range c.Options {
			if v.Mapping.MappingID == m.MappingID {
				return ""
			}
		}
		switch c.Reason {
		case "", "PortCountMismatch", "Denied", "FirewallGroupForbidden", "FirewallPortMismatch", "FirewallAddressIneligible":
			continue
		}
		// Use private selectors, not the redacted dimensions published
		// to the caller. An unresolved sibling must not retain this slot.
		if c.scope != nil {
			if c.scope.covers(old) {
				return ""
			}
			continue
		}
		d := parseSelectors(r.App.Spec.Mappings[c.Index], r.Policy, r.Service)
		if (c.Protocol == "" || c.Protocol == m.Protocol) && d.couldCover(r, old) {
			return ""
		}
	}
	return "Replaced"
}

func (d selectors) couldCover(r Request, old Prior) bool {
	m := old.Mapping
	if d.mismatchedPorts() || !d.includesProtocol(m.Protocol) || d.raw.ExternalPorts == nil && m.ExternalPort != m.TargetPort {
		return false
	}
	var spec api.NATGatewaySpec
	if r.Gateway != nil {
		spec = r.Gateway.Spec
	}
	for f, vip := range d.targets() {
		if d.target(r.App.Namespace, spec, f, vip, m.Protocol).covers(old) {
			return true
		}
	}
	return false
}

func (t selectedTarget) covers(old Prior) bool {
	m, a := old.Mapping, t.dnat
	target, _ := netip.ParseAddr(m.TargetAddress)
	if m.Mode == "Firewall" && t.explicitGroup {
		return false
	}
	return string(t.family) == m.Family && (!a.VIP.IsValid() || a.VIP == target) &&
		a.Protocol == m.Protocol && (a.Service == 0 || a.Service == m.TargetPort) &&
		(a.External == 0 || a.External == m.ExternalPort) &&
		(a.Group == "" || old.Group == "" || a.Group == string(old.Group))
}

// Invalid also applies to protected candidates without device priority.
func (in Input) Invalid(r Request, v Prior) bool { return in.invalid(r, v) != "" }
