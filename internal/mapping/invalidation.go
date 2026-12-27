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
	m := old.Mapping
	g := in.Gateway
	if g != nil {
		group := ""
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
		vip, _ := netip.ParseAddr(m.TargetAddress)
		a := Access{r.App.Namespace, m.Protocol, m.Mode, group, vip, m.ExternalPort, m.TargetPort}
		if a.Match(g.Spec.Policies) != Allowed {
			return "Revoked"
		}
		for _, v := range g.Spec.ExternalIPGroups {
			if string(v.Name) == group && v.Mode != "Dynamic" && !slices.Contains(v.Addresses, api.Name(m.ExternalAddress)) {
				return "MemberRemoved"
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
			if ip.IP == m.TargetAddress {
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
	uncertain := false
	for _, c := range r.Choices {
		for _, v := range c.Options {
			if v.Mapping.MappingID == m.MappingID {
				return ""
			}
		}
		switch c.Reason {
		case "", "PortCountMismatch", "Denied":
		default:
			uncertain = uncertain || couldCover(r, c.Index, old)
		}
	}
	if uncertain {
		return ""
	}
	return "Replaced"
}

func couldCover(r Request, index int, old Prior) bool {
	g := r.App.Spec.Mappings[index]
	m := old.Mapping
	if len(g.Protocols) > 0 && !slices.Contains(g.Protocols, api.Protocol(m.Protocol)) {
		return false
	}
	if len(g.IPs) > 0 && !slices.Contains(g.IPs, api.Name(m.TargetAddress)) {
		return false
	}
	families := g.Families
	if len(families) == 0 && len(g.IPs) == 0 && r.Policy != nil {
		families = r.Policy.Families
	}
	if len(families) > 0 && !slices.Contains(families, "IPv4") {
		return false
	}
	if g.ServicePorts != nil {
		if n, v, _ := Ports(g.ServicePorts.String()); n == 1 && v != m.TargetPort {
			return false
		}
	}
	if g.ExternalPorts != nil {
		if n, v, _ := Ports(g.ExternalPorts.String()); n == 1 && v != m.ExternalPort {
			return false
		}
	} else if m.ExternalPort != m.TargetPort {
		return false
	}
	if r.Gateway != nil && old.Group != "" {
		group := Group(r.Gateway.Spec, g, "IPv4")
		if group.Name != "" && group.Name != old.Group {
			return false
		}
	}
	return true
}

// Invalid also applies to protected candidates without device priority.
func (in Input) Invalid(r Request, v Prior) bool { return in.invalid(r, v) != "" }
