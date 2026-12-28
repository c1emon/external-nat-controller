package mapping

import (
	"iter"
	"net/netip"
	"slices"
	"strings"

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
	port  uint16 // zero for an unknown or unexpanded port
	expr  string
}

func selectPort(v *intstr.IntOrString) portSelection {
	n, first, ok := Ports(v.String())
	if !ok || n != 1 {
		first = 0
	}
	return portSelection{n, first, v.String()}
}

func parseSelectors(g api.MappingGroup, p *Policy, svc *core.Service) selectors {
	d := selectors{raw: g, protocols: g.Protocols, families: g.Families}
	if len(g.IPs)+len(g.Families) == 0 && p != nil {
		d.families = p.Families
	}
	if g.ServicePorts != nil {
		d.service = selectPort(g.ServicePorts)
	} else if svc != nil && len(svc.Spec.Ports) == 1 {
		d.service = portSelection{count: 1, port: uint16(svc.Spec.Ports[0].Port)}
	}
	d.external = d.service
	if g.ExternalPorts != nil {
		d.external = selectPort(g.ExternalPorts)
	}
	return d
}

func (d selectors) mismatchedPorts() bool {
	// An omitted Service selector can only ever resolve to one port.
	return max(1, d.service.count) != max(1, d.external.count)
}

// Walk matching runs of two already validated lists. Large ranges need
// neither a pair slice nor a scan of every port to locate an old mapping.
type portRun struct {
	service, external uint16
	n                 int
}

func (p *portSelection) nextRun() {
	item, rest, _ := strings.Cut(p.expr, ",")
	p.expr = rest
	p.count, p.port, _ = Ports(item)
}

func (d selectors) runs() iter.Seq[portRun] {
	return func(yield func(portRun) bool) {
		if d.mismatchedPorts() {
			return
		}
		if d.service.count <= 1 {
			yield(portRun{d.service.port, d.external.port, 1})
			return
		}
		s, e := d.service, d.external
		s.count, e.count = 0, 0
		for s.count != 0 || s.expr != "" {
			if s.count == 0 {
				s.nextRun()
			}
			if e.count == 0 {
				e.nextRun()
			}
			n := min(s.count, e.count)
			if n == 0 || !yield(portRun{s.port, e.port, n}) {
				return
			}
			s.count, e.count = s.count-n, e.count-n
			s.port, e.port = s.port+uint16(n), e.port+uint16(n)
		}
	}
}

type servicePorts map[uint16][]api.Protocol

func indexPorts(svc *core.Service) servicePorts {
	ports := servicePorts{}
	if svc != nil {
		for _, v := range svc.Spec.Ports {
			p := uint16(v.Port)
			ports[p] = append(ports[p], api.Protocol(v.Protocol))
		}
	}
	return ports
}

func (d selectors) pairs(ports servicePorts) iter.Seq[selectors] {
	return func(yield func(selectors) bool) {
		for run := range d.runs() {
			for i := range run.n {
				p := d
				p.service.port, p.external.port = run.service+uint16(i), run.external+uint16(i)
				if len(p.protocols) == 0 {
					p.protocols = ports[p.service.port]
				}
				if !yield(p) {
					return
				}
			}
		}
	}
}

// Restrict a possibly huge request to pairs intersecting one old tuple.
func (d selectors) touching(service, external uint16) iter.Seq[selectors] {
	return func(yield func(selectors) bool) {
		for run := range d.runs() {
			if run.service == 0 {
				if run.external != 0 {
					// With a different external port only the exact old
					// target can conflict. Otherwise any listener could.
					if run.external != external {
						d.service.port = service
					}
					yield(d)
					return
				}
				// Both omitted: the unknown number must be equal on
				// both sides of any possible competing pair.
				d.service.port, d.external.port = service, service
				if yield(d) && external != service {
					d.service.port, d.external.port = external, external
					yield(d)
				}
				return
			}
			i, j := int(service)-int(run.service), int(external)-int(run.external)
			for _, offset := range []int{i, j} {
				if offset >= 0 && offset < run.n {
					p := d
					p.service.port, p.external.port = run.service+uint16(offset), run.external+uint16(offset)
					if !yield(p) {
						return
					}
				}
				if i == j {
					break
				}
			}
		}
	}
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
