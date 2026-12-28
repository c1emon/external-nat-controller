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
	spec := r.Gateway.Spec
	for _, g := range r.App.Spec.Mappings {
		d := parseSelectors(g, r.Policy, svc)
		if d.mismatchedPorts() {
			continue
		}
		protocols := d.protocols
		if len(protocols) == 0 {
			protocols = []api.Protocol{""}
		}
		// Repeated selectors do not create additional references. Stream
		// alternatives without materializing a potentially oversized request.
		seen := map[api.Protocol]bool{}
		for _, proto := range protocols {
			if seen[proto] {
				continue
			}
			seen[proto] = true
			for f, vip := range d.targets() {
				t := d.target(r.App.Namespace, spec, f, vip, string(proto))
				if !move && (t.group.Name == "" || !changed[t.group.Name]) {
					continue
				}
				if t.references(spec, svc, move) {
					return true
				}
			}
		}
	}
	return false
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
