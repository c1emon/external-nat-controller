package mapping

import (
	"iter"
	"net/netip"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Keep the declaration separate from inferred facts. In particular a known
// protocol or family isn't necessarily safe to expose on a denied choice.
type selectors struct {
	raw               api.MappingGroup
	service, external portSelection
	protocols         []api.Protocol
	families          []api.Family
}

type portSelection struct {
	count int
	// Zero is unknown, including ranges unsupported by this phase.
	port uint16
}

func selectPort(v *intstr.IntOrString) portSelection {
	n, first, ok := Ports(v.String())
	if !ok || n != 1 {
		first = 0
	}
	return portSelection{n, first}
}

func parseSelectors(g api.MappingGroup, p *Policy, svc *core.Service) selectors {
	d := selectors{raw: g, protocols: g.Protocols, families: g.Families}
	if len(g.IPs)+len(g.Families) == 0 && p != nil {
		d.families = p.Families
	}
	if g.ServicePorts != nil {
		d.service = selectPort(g.ServicePorts)
	} else if svc != nil && len(svc.Spec.Ports) == 1 {
		d.service = portSelection{1, uint16(svc.Spec.Ports[0].Port)}
	}
	d.external = d.service
	if g.ExternalPorts != nil {
		d.external = selectPort(g.ExternalPorts)
	}
	if len(d.protocols) == 0 && svc != nil && d.service.port != 0 {
		d.protocols = nil
		for _, v := range svc.Spec.Ports {
			if v.Port == int32(d.service.port) {
				d.protocols = append(d.protocols, api.Protocol(v.Protocol))
			}
		}
	}
	return d
}

func (d selectors) mismatchedPorts() bool {
	return d.service.count != 0 && d.service.count != d.external.count
}

func (d selectors) portReason() string {
	switch {
	case d.service.count == 0:
		return "AmbiguousPort"
	case d.mismatchedPorts():
		return "PortCountMismatch"
	case d.service.count != 1:
		return "UnsupportedFeature"
	case len(d.protocols) == 0:
		return "MissingPort"
	}
	return ""
}

func (d selectors) width() int { return max(len(d.raw.IPs), len(d.families)) }

func (d selectors) includesProtocol(protocol string) bool {
	return len(d.protocols) == 0 || slices.Contains(d.protocols, api.Protocol(protocol))
}

// Unknown defaults can neither authorize a choice nor exclude either family.
func (d selectors) targets() iter.Seq2[api.Family, netip.Addr] {
	return func(yield func(api.Family, netip.Addr) bool) {
		if len(d.raw.IPs) > 0 {
			for _, raw := range d.raw.IPs {
				ip := gateway.ParseAddress(string(raw))
				if !yield(family(ip), ip) {
					return
				}
			}
			return
		}
		families := d.families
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

// The requested DNAT group name constrains policy even if no such group
// exists. Only the matched group can establish a group reference or identity.
type selectedTarget struct {
	family        api.Family
	group         api.ExternalIPGroup
	explicitGroup bool
	dnat          Access
}

func (d selectors) target(ns string, spec api.NATGatewaySpec, f api.Family, vip netip.Addr, protocol string) selectedTarget {
	group := Group(spec, d.raw, f)
	a := Access{Namespace: ns, Mode: "DNAT", Group: string(group.Name), Service: d.service.port, External: d.external.port, Protocol: protocol, VIP: vip}
	ref := groupRef(d.raw, f)
	if ref != nil {
		a.Group = string(*ref)
	}
	return selectedTarget{family: f, group: group, explicitGroup: ref != nil, dnat: a}
}

// Check after platform authorization so failures never disclose a denied VIP's mode.
func (t selectedTarget) directBlock(vip netip.Addr) string {
	switch {
	case t.explicitGroup:
		return "FirewallGroupForbidden"
	case t.dnat.External != t.dnat.Service:
		return "FirewallPortMismatch"
	case !gateway.DirectAddress(vip):
		return "FirewallAddressIneligible"
	}
	return ""
}

func (t selectedTarget) vips(svc *core.Service) iter.Seq[netip.Addr] {
	return func(yield func(netip.Addr) bool) {
		seen := map[netip.Addr]bool{}
		for _, in := range svc.Status.LoadBalancer.Ingress {
			ip := gateway.ParseAddress(in.IP)
			if !ip.IsValid() || family(ip) != t.family || t.dnat.VIP.IsValid() && t.dnat.VIP != ip || seen[ip] {
				continue
			}
			seen[ip] = true
			if !yield(ip) {
				return
			}
		}
	}
}

// An unknown IPv6 mode permits checking both scopes for a gateway
// reference. It never selects a group or authorizes a candidate.
type permissions struct {
	mode           string
	dnat, firewall Match
}

func (t selectedTarget) permissions(spec api.NATGatewaySpec, vip netip.Addr) permissions {
	m := permissions{mode: EntryMode(spec, vip)}
	if t.family == "IPv4" {
		m.mode = "DNAT"
	}
	a := t.dnat
	a.VIP = vip
	if m.mode != "Firewall" {
		m.dnat = a.match(spec.Policies, t.family)
	}
	if m.mode != "DNAT" {
		a.Mode, a.Group = "Firewall", ""
		m.firewall = a.match(spec.Policies, t.family)
	}
	return m
}
