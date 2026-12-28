package mapping

import (
	"net/netip"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
)

// References checks protection after cross-namespace authorization and
// validation. It needs compatible local facts, not eligibility or a device
// identity. Missing Service data cannot erase a known declaration.
func (r Request) References(move bool, changed map[api.GroupName]bool) bool {
	svc := r.Service
	if svc != nil && (svc.DeletionTimestamp != nil || svc.Spec.Type != core.ServiceTypeLoadBalancer) {
		svc = nil
	}
	ports := indexPorts(svc)
	for _, g := range r.App.Spec.Mappings {
		d := parseSelectors(g, r.Policy, svc)
		if d.mismatchedPorts() {
			continue
		}
		// Filter whole rules against the paired ports once, separately
		// from the VIPs. Never cross two rules or flatten a large product.
		spec := r.Gateway.Spec
		spec.Policies = nil
		for _, rule := range r.Gateway.Spec.Policies {
			if matches(rule.AllowedNamespaces, r.App.Namespace) && d.compatible(rule, ports) {
				spec.Policies = append(spec.Policies, rule)
			}
		}
		if len(spec.Policies) == 0 {
			continue
		}
		for f, vip := range d.targets() {
			t := d.target(r.App.Namespace, spec, f, vip, "")
			if !move && (t.group.Name == "" || !changed[t.group.Name]) {
				continue
			}
			if t.references(spec, svc, move) {
				return true
			}
		}
	}
	return false
}

// Intersect allowed port intervals by their positions in each paired run.
// An unspecified protocol with no Service fact remains possible, whereas
// a known Service listener must match a protocol in the same rule.
func (d selectors) compatible(rule api.Policy, ports servicePorts) bool {
	if len(rule.AllowedProtocols) == 0 {
		return false
	}
	accepted := func(protocols []api.Protocol) bool {
		for _, p := range protocols {
			if matches(rule.AllowedProtocols, string(p)) {
				return true
			}
		}
		return len(protocols) == 0
	}
	if !accepted(d.protocols) {
		return false
	}
	for run := range d.runs() {
		if run.service == 0 {
			if run.external != 0 {
				return allows(rule.AllowedServicePorts, 0) && allows(rule.AllowedExternalPorts, run.external)
			}
			// When both are omitted the same unknown number must fit both.
			run = portRun{1, 1, 65535}
		}
		for _, s := range rule.AllowedServicePorts {
			lo, hi := offsets(s.String(), run.service)
			for _, e := range rule.AllowedExternalPorts {
				start, end := offsets(e.String(), run.external)
				start, end = max(0, start, lo), min(run.n, end, hi)
				if start >= end {
					continue
				}
				if len(d.protocols) > 0 || d.service.count == 0 {
					return true
				}
				for i := start; i < end; i++ {
					if accepted(ports[run.service+uint16(i)]) {
						return true
					}
				}
			}
		}
	}
	return false
}

func offsets(allowed string, base uint16) (int, int) {
	if allowed == "*" {
		return 0, 65535
	}
	n, first, ok := Ports(allowed)
	if !ok {
		return 0, 0
	}
	i := int(first) - int(base)
	return i, i + n
}

func (t selectedTarget) references(spec api.NATGatewaySpec, svc *core.Service, move bool) bool {
	protects := func(vip netip.Addr) bool {
		p := t.permissions(spec, vip)
		if move {
			return p.dnat != Excluded || p.firewall != Excluded
		}
		return p.mode == "DNAT" && p.dnat != Excluded
	}
	if svc == nil || t.dnat.VIP.IsValid() {
		return protects(t.dnat.VIP)
	}
	found := false
	for vip := range t.vips(svc) {
		found = true
		if protects(vip) {
			return true
		}
	}
	// No VIP is different from a known set of denied VIPs.
	return !found && protects(netip.Addr{})
}
