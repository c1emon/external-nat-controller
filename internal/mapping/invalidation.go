package mapping

import (
	"net/netip"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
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
				} else if id.Name == old.Group && id.GroupID != "" {
					return "GroupReplaced"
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
				if string(v.Name) == group && !groupMember(g.Spec, v, m) {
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
	if r.Reason != "" && r.Reason != "CapacityExceeded" {
		return ""
	}
	for _, g := range r.App.Spec.Mappings {
		d := parseSelectors(g, r.Policy, r.Service)
		if d.couldCover(r, old) {
			return ""
		}
	}
	return "Replaced"
}

func (d selectors) couldCover(r Request, old Prior) bool {
	_, ok := d.priorTarget(r, old)
	return ok
}

// Check an exact old pair using the written ranges, then the target axis.
// Neither capacity exhaustion nor a missing Service requires rebuilding
// the full set of logical choices to decide which declarations disappeared.
func (d selectors) priorTarget(r Request, old Prior) (selectedTarget, bool) {
	m := old.Mapping
	if d.mismatchedPorts() || !d.includesProtocol(m.Protocol) || d.raw.ExternalPorts == nil && m.ExternalPort != m.TargetPort {
		return selectedTarget{}, false
	}
	for p := range d.touching(m.TargetPort, m.ExternalPort) {
		if p.service.port != 0 && p.service.port != m.TargetPort || p.external.port != 0 && p.external.port != m.ExternalPort {
			continue
		}
		var spec api.NATGatewaySpec
		if r.Gateway != nil {
			spec = r.Gateway.Spec
		}
		for f, vip := range p.targets() {
			t := p.target(r.App.Namespace, spec, f, vip, m.Protocol)
			if t.covers(old) {
				return t, true
			}
		}
		break // Repeated instances of this pair have the same target scope.
	}
	return selectedTarget{}, false
}

// AuthorizedChoice is for projecting a retained record when the request
// exceeds the expansion budget. It grants no new eligibility or selection.
func (r Request) AuthorizedChoice(old Candidate, source string) (Choice, bool) {
	if r.App == nil || r.App.DeletionTimestamp != nil || r.Service == nil || r.Service.DeletionTimestamp != nil ||
		r.Gateway == nil || r.Service.Spec.Type != core.ServiceTypeLoadBalancer ||
		r.Reason != "" && r.Reason != "CapacityExceeded" ||
		!r.Policy.Reference(r.App.Namespace, string(r.App.Spec.ServiceRef.Namespace)) {
		return Choice{}, false
	}
	m := old.Mapping
	item, err := Identify(old.Owner, m)
	if err != nil || item.MappingID != m.MappingID || !hasServicePort(r.Service, m.TargetPort, m.Protocol) {
		return Choice{}, false
	}
	published := false
	for _, ingress := range r.Service.Status.LoadBalancer.Ingress {
		if sameAddress(ingress.IP, m.TargetAddress) {
			published = true
			break
		}
	}
	if !published {
		return Choice{}, false
	}
	var best Choice
	for i, g := range r.App.Spec.Mappings {
		d := parseSelectors(g, r.Policy, r.Service)
		if d.width() == 0 || d.service.count == 0 {
			continue
		}
		t, ok := d.priorTarget(r, Prior{Candidate: old})
		if ok && t.authorizedMember(r.Gateway, r.owner(), lookupGroupID(r.Gateway, t.group.Name), old) {
			next := groupSource(g)
			if best.Count == 0 || preferSource(source, next, best.Source) {
				best = Choice{Index: i, Source: next, Count: 1, Family: m.Family, Protocol: m.Protocol, ExternalPort: m.ExternalPort, TargetPort: m.TargetPort,
					ExternalAddress: m.ExternalAddress, TargetAddress: m.TargetAddress, Options: []Candidate{old}, scope: &t}
			}
			if source != "" && source == best.Source {
				break
			}
		}
	}
	return best, best.Count != 0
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
