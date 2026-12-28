package mapping

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"net/netip"
	"slices"
)

type Candidate struct {
	Owner       Owner
	Mapping     gateway.Mapping
	PortError   bool
	Reservation string
	Group       api.GroupName
}
type Choice struct {
	Index int
	// Only explicit selectors and locally authorized candidates are public.
	Family   string
	Protocol string
	Options  []Candidate
	Reason   string
	Count    int
	missing  *missingVIP
}

// A missing VIP is never an option for checks or writes. Keep just the
// resolved scope needed to recognize authorized cleanup of the same slot.
type missingVIP struct {
	owner           Owner
	access          Access
	externalAddress string
}

func (c Choice) MissingTarget(g *api.NATGateway, old Candidate) bool {
	x := c.missing
	if x == nil || g == nil || x.owner != old.Owner || !sameAddress(x.externalAddress, old.Mapping.ExternalAddress) || string(g.Spec.Interface) != old.Mapping.Interface {
		return false
	}
	a, m := x.access, old.Mapping
	vip, err := netip.ParseAddr(m.TargetAddress)
	if err != nil || a.VIP.IsValid() && a.VIP != vip || a.Protocol != m.Protocol || a.Mode != m.Mode || a.External != m.ExternalPort || a.Service != m.TargetPort {
		return false
	}
	a.VIP = vip
	return EntryMode(g.Spec, vip) == m.Mode && a.Match(g.Spec.Policies) == Allowed
}

type Request struct {
	App       *api.NATMapping
	Gateway   *api.NATGateway
	Service   *core.Service
	Policy    *Policy
	Reason    string
	Choices   []Choice
	OverLimit bool
}

// The admission envelope reserves 256 bytes per result within 1 MiB.
const MaxChoices = 4096

type portErrorKey struct {
	ip       netip.Addr
	port     int32
	protocol string
}

func hasServicePort(svc *core.Service, port uint16, protocol string) bool {
	return slices.ContainsFunc(svc.Spec.Ports, func(v core.ServicePort) bool {
		return v.Port == int32(port) && string(v.Protocol) == protocol
	})
}

func (r *Request) Resolve() {
	r.Choices = nil
	if Count(r.App.Spec, r.Policy) > MaxChoices {
		r.OverLimit = true
		r.Reason = "CapacityExceeded"
		return
	}
	if r.Reason != "" {
		return
	}
	if r.Service == nil || r.Service.DeletionTimestamp != nil {
		r.Reason = "WaitingService"
		return
	}
	if r.Service.Spec.Type != core.ServiceTypeLoadBalancer {
		r.Reason = "NotLoadBalancer"
		return
	}
	if r.Gateway == nil {
		r.Reason = "WaitingGateway"
		return
	}
	// Bound the intermediate alternatives independently of the final
	// logical count. Multiple VIPs can compete for one result slot.
	budget := MaxChoices
	errors := map[portErrorKey]bool{}
	for _, entry := range r.Service.Status.LoadBalancer.Ingress {
		ip := gateway.ParseAddress(entry.IP)
		if !ip.IsValid() {
			continue
		}
		for _, port := range entry.Ports {
			if port.Error != nil && *port.Error != "" {
				errors[portErrorKey{ip, port.Port, string(port.Protocol)}] = true
			}
		}
	}
	for i, g := range r.App.Spec.Mappings {
		var explicit string
		add := func(reason string) {
			r.Choices = append(r.Choices, Choice{Index: i, Protocol: explicit, Reason: reason, Count: 1})
		}
		var port, external uint16
		ns, ne := 1, 1
		if g.ServicePorts != nil {
			ns, port, _ = Ports(g.ServicePorts.String())
		} else if len(r.Service.Spec.Ports) == 1 {
			port = uint16(r.Service.Spec.Ports[0].Port)
		} else {
			add("AmbiguousPort")
			continue
		}
		if g.ExternalPorts != nil {
			ne, external, _ = Ports(g.ExternalPorts.String())
		} else {
			ne, external = ns, port
		}
		if ns != ne {
			add("PortCountMismatch")
			continue
		}
		if ns != 1 {
			add("UnsupportedFeature")
			continue
		}
		protocols := g.Protocols
		if len(protocols) == 0 {
			for _, v := range r.Service.Spec.Ports {
				if v.Port == int32(port) {
					protocols = append(protocols, api.Protocol(v.Protocol))
				}
			}
		}
		if len(protocols) == 0 {
			add("MissingPort")
			continue
		}
		width := max(1, len(g.IPs), len(g.Families))
		if len(g.IPs)+len(g.Families) == 0 && r.Policy != nil {
			width = len(r.Policy.Families)
		}
		if len(protocols) > (MaxChoices-len(r.Choices))/width {
			r.Choices = nil
			r.Reason = "CapacityExceeded"
			r.OverLimit = true
			return
		}
		for _, proto := range protocols {
			if len(g.Protocols) > 0 {
				explicit = string(proto)
			}
			if proto != "TCP" && proto != "UDP" {
				add("UnsupportedFeature")
				continue
			}
			if !hasServicePort(r.Service, port, string(proto)) {
				add("MissingPort")
				continue
			}
			one := func(f api.Family, ip netip.Addr) {
				if budget < 0 {
					return
				}
				c := r.resolveTarget(g, f, ip, port, external, string(proto), errors, &budget)
				c.Index = i
				c.Protocol = explicit
				if len(g.Families)+len(g.IPs) > 0 || len(c.Options) > 0 {
					c.Family = string(f)
				}
				if len(c.Options) > 0 {
					c.Protocol = string(proto)
				}
				r.Choices = append(r.Choices, c)
			}
			if len(g.IPs) > 0 {
				for _, v := range g.IPs {
					ip := gateway.ParseAddress(string(v))
					one(family(ip), ip)
				}
				continue
			}
			families := g.Families
			if len(families) == 0 {
				if r.Policy == nil {
					add("PolicyUnknown")
					continue
				}
				families = r.Policy.Families
			}
			for _, f := range families {
				one(f, netip.Addr{})
			}
		}
		if budget < 0 {
			r.Choices = nil
			r.OverLimit = true
			r.Reason = "CapacityExceeded"
			return
		}
	}
}
func (r Request) resolveTarget(g api.MappingGroup, f api.Family, want netip.Addr, port, external uint16, protocol string, portErrors map[portErrorKey]bool, budget *int) Choice {
	c := Choice{Count: 1, Reason: "WaitingVIP"}
	gw, svc := r.Gateway, r.Service
	group := Group(gw.Spec, g, f)
	a := Access{Namespace: r.App.Namespace, Group: string(group.Name), Protocol: protocol, Mode: "DNAT", Service: port, External: external}
	if ref := groupRef(g, f); ref != nil {
		a.Group = string(*ref)
	}
	owner := Owner{MappingUID: string(r.App.UID), GatewayUID: string(gw.UID), ServiceUID: string(svc.UID)}
	if svc.Spec.LoadBalancerClass != nil {
		owner.Class = *svc.Spec.LoadBalancerClass
	}
	for _, id := range gw.Status.ExternalIPGroups {
		if id.Name == group.Name {
			owner.GroupID = id.GroupID
		}
	}
	reservation := r.Policy.ReservationMode(owner.Class)
	seen := map[netip.Addr]bool{}
	for _, in := range svc.Status.LoadBalancer.Ingress {
		ip := gateway.ParseAddress(in.IP)
		if !ip.IsValid() || family(ip) != f || want.IsValid() && want != ip || seen[ip] {
			continue
		}
		seen[ip] = true
		a.VIP = ip
		// A denied candidate must not disclose VIP-derived mode details.
		if mode := EntryMode(gw.Spec, ip); mode != "DNAT" {
			firewall := a
			firewall.Mode, firewall.Group = "Firewall", ""
			switch {
			case mode == "Firewall" && firewall.Match(gw.Spec.Policies) == Allowed:
				c.Reason = "UnsupportedFeature"
			case mode == "" && (a.Match(gw.Spec.Policies) == Allowed || firewall.Match(gw.Spec.Policies) == Allowed):
				c.Reason = "NoMatchingMode"
			case c.Reason == "WaitingVIP":
				c.Reason = "Denied"
			}
			continue
		}
		if access := a.Match(gw.Spec.Policies); access != Allowed || group.Name == "" {
			if access != Excluded && group.Name == "" {
				c.Reason = "WaitingGroup"
			}
			if c.Reason == "WaitingVIP" {
				c.Reason = "Denied"
			}
			continue
		}
		if group.Mode == "Dynamic" || len(group.Addresses) != 1 {
			c.Reason = "UnsupportedFeature"
			c.Count = max(1, len(group.Addresses))
			return c
		}
		*budget--
		if *budget < 0 {
			return Choice{Reason: "CapacityExceeded"}
		}
		item, err := Identify(owner, gateway.Mapping{Interface: string(gw.Spec.Interface), Family: string(f), Mode: "DNAT", Protocol: protocol, AddressType: "Static", ExternalAddress: string(group.Addresses[0]), ExternalPort: external, TargetAddress: ip.String(), TargetPort: port})
		if err != nil {
			c.Reason = "IdentityUnknown"
			return c
		}
		cand := Candidate{Owner: owner, Mapping: item, Reservation: reservation, Group: group.Name}
		cand.PortError = portErrors[portErrorKey{ip, int32(port), protocol}]
		c.Options = append(c.Options, cand)
	}
	if len(c.Options) > 0 {
		c.Reason = ""
	} else if c.Reason == "WaitingVIP" && group.Mode != "Dynamic" && len(group.Addresses) == 1 {
		a.VIP = want
		c.missing = &missingVIP{owner: owner, access: a, externalAddress: string(group.Addresses[0])}
	}
	return c
}

// Select only after all same-revision check results and known conflicts are available.
func (c Choice) Select(decisions map[string]string) (Candidate, string) {
	if c.Reason != "" {
		return Candidate{}, c.Reason
	}
	var chosen Candidate
	allowed := 0
	unknown := false
	for _, o := range c.Options {
		switch decisions[o.Mapping.MappingID] {
		case "Allow":
			chosen = o
			allowed++
		case "Deny":
		default:
			unknown = true
		}
	}
	switch {
	case unknown:
		return Candidate{}, "Unknown"
	case allowed == 0:
		return Candidate{}, "Denied"
	case allowed > 1:
		return Candidate{}, "AmbiguousVIP"
	case chosen.PortError:
		return chosen, "PortError"
	case chosen.Reservation == "":
		return chosen, "ReservationUnknown"
	}
	return chosen, ""
}
func Count(s api.NATMappingSpec, p *Policy) int64 {
	var total int64
	for _, g := range s.Mappings {
		n := max(len(g.Families), len(g.IPs))
		if n == 0 && p != nil {
			n = len(p.Families)
		}
		ports := 1
		for _, v := range []*intstr.IntOrString{g.ServicePorts, g.ExternalPorts} {
			if v != nil {
				x, _, _ := Ports(v.String())
				ports = max(ports, x)
			}
		}
		total += int64(max(1, n)) * int64(max(1, len(g.Protocols))) * int64(ports)
		if total > 1<<30 {
			return 1 << 30
		}
	}
	return total
}
