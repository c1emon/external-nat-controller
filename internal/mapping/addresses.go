package mapping

import (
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

func selectedFamily(g api.MappingGroup, p *Policy, f api.Family) bool {
	if len(g.IPs) > 0 {
		return slices.ContainsFunc(g.IPs, func(s api.Name) bool { return family(gateway.ParseAddress(string(s))) == f })
	}
	if len(g.Families) != 0 {
		return slices.Contains(g.Families, f)
	}
	// An unknown policy is not evidence of exclusion.
	return p == nil || slices.Contains(p.Families, f)
}
