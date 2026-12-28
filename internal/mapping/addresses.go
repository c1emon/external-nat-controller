package mapping

import (
	"iter"
	"net/netip"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
)

func family(ip netip.Addr) api.Family {
	if ip.Is4() {
		return "IPv4"
	}
	if ip.Is6() {
		return "IPv6"
	}
	return ""
}

// EntryMode is determined by the Service VIP, never the external address.
// There is no implicit IPv6 mode, even for a private VIP.
func EntryMode(s api.NATGatewaySpec, vip netip.Addr) string {
	if vip.Is4() {
		return "DNAT"
	}
	if s.IPv6 != nil && vip.Is6() && !vip.Is4In6() && vip.Zone() == "" {
		for _, rule := range s.IPv6.Rules {
			for _, cidr := range rule.CIDRs {
				if p, err := netip.ParsePrefix(string(cidr)); err == nil && p.Contains(vip) {
					return rule.Mode
				}
			}
		}
	}
	return ""
}

func sameAddress(a, b string) bool {
	if a == b {
		return true
	}
	x := gateway.ParseAddress(a)
	return x.IsValid() && x == gateway.ParseAddress(b)
}

func hasAddress(list []api.Name, address string) bool {
	return slices.ContainsFunc(list, func(s api.Name) bool { return sameAddress(string(s), address) })
}

// PossibleTargets preserves explicit VIPs even before Service resolution.
// An unknown VIP or default policy cannot prove that a target is excluded.
func PossibleTargets(g api.MappingGroup, p *Policy) iter.Seq2[api.Family, netip.Addr] {
	return func(yield func(api.Family, netip.Addr) bool) {
		if len(g.IPs) > 0 {
			for _, raw := range g.IPs {
				ip := gateway.ParseAddress(string(raw))
				if !yield(family(ip), ip) {
					return
				}
			}
			return
		}
		families := g.Families
		if len(families) == 0 && p != nil {
			families = p.Families
		}
		if len(families) == 0 {
			families = []api.Family{"IPv4", "IPv6"}
		}
		for _, f := range families {
			if !yield(f, netip.Addr{}) {
				return
			}
		}
	}
}
