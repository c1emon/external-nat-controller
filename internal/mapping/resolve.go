package mapping

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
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
	scope    *selectedTarget
}

// A missing VIP is never an option for checks or writes. Keep just the
// resolved scope needed to recognize authorized cleanup of the same slot.
type missingVIP struct {
	owner   Owner
	groupID string
}

func (c Choice) MissingTarget(g *api.NATGateway, old Candidate) bool {
	x := c.missing
	if x == nil || g == nil || string(g.Spec.Interface) != old.Mapping.Interface {
		return false
	}
	a, m := c.scope.dnat, old.Mapping
	vip, err := netip.ParseAddr(m.TargetAddress)
	if err != nil || a.VIP.IsValid() && a.VIP != vip || string(c.scope.family) != m.Family || a.Protocol != m.Protocol || a.External != m.ExternalPort || a.Service != m.TargetPort {
		return false
	}
	owner := x.owner
	if m.Mode == "Firewall" {
		if c.scope.directBlock(vip) != "" || !sameAddress(m.TargetAddress, m.ExternalAddress) {
			return false
		}
		a.Mode, a.Group = "Firewall", ""
	} else {
		group := c.scope.group
		if group.Mode == "Dynamic" || len(group.Addresses) != 1 || !hasAddress(group.Addresses, m.ExternalAddress) {
			return false
		}
		owner.GroupID = x.groupID
	}
	a.VIP = vip
	return owner == old.Owner && EntryMode(g.Spec, vip) == m.Mode && a.Match(g.Spec.Policies) == Allowed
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

func (r *Request) exceedCapacity() {
	r.Choices = nil
	r.OverLimit = true
	r.Reason = "CapacityExceeded"
}

func (r *Request) Resolve() {
	r.Choices = nil
	if Count(r.App.Spec, r.Policy) > MaxChoices {
		r.exceedCapacity()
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
		// Even an error before protocol inference occupies one result.
		if len(r.Choices) >= MaxChoices {
			r.exceedCapacity()
			return
		}
		var explicit string
		add := func(reason string) {
			r.Choices = append(r.Choices, Choice{Index: i, Protocol: explicit, Reason: reason, Count: 1})
		}
		d := parseSelectors(g, r.Policy, r.Service)
		if reason := d.portReason(); reason != "" {
			add(reason)
			continue
		}
		if len(d.protocols) > (MaxChoices-len(r.Choices))/max(1, d.width()) {
			r.exceedCapacity()
			return
		}
		for _, proto := range d.protocols {
			if len(g.Protocols) > 0 {
				explicit = string(proto)
			}
			if proto != "TCP" && proto != "UDP" {
				add("UnsupportedFeature")
				continue
			}
			if !hasServicePort(r.Service, d.service.port, string(proto)) {
				add("MissingPort")
				continue
			}
			if d.width() == 0 {
				add("PolicyUnknown")
				continue
			}
			for f, ip := range d.targets() {
				if budget < 0 {
					break
				}
				t := d.target(r.App.Namespace, r.Gateway.Spec, f, ip, string(proto))
				c := r.resolveTarget(t, errors, &budget)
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
		}
		if budget < 0 {
			r.exceedCapacity()
			return
		}
	}
}
func (r Request) resolveTarget(t selectedTarget, portErrors map[portErrorKey]bool, budget *int) Choice {
	c := Choice{Count: 1, Reason: "WaitingVIP", scope: &t}
	gw, svc := r.Gateway, r.Service
	group, a := t.group, t.dnat
	owner := Owner{MappingUID: string(r.App.UID), GatewayUID: string(gw.UID), ServiceUID: string(svc.UID)}
	if svc.Spec.LoadBalancerClass != nil {
		owner.Class = *svc.Spec.LoadBalancerClass
	}
	groupID := ""
	for _, id := range gw.Status.ExternalIPGroups {
		if id.Name == group.Name {
			groupID = id.GroupID
		}
	}
	reservation := r.Policy.ReservationMode(owner.Class)
	// Several rejected VIPs can share a result. Keep the same diagnostic
	// regardless of the order in which the Service published them.
	failures := []string{"WaitingVIP", "Denied", "NoMatchingMode", "FirewallAddressIneligible", "FirewallGroupForbidden", "FirewallPortMismatch", "WaitingGroup", "UnsupportedFeature", "IdentityUnknown"}
	reject := func(reason string) {
		if slices.Index(failures, reason) > slices.Index(failures, c.Reason) {
			c.Reason = reason
		}
	}
	for ip := range t.vips(svc) {
		access := t.permissions(gw.Spec, ip)
		cand := Candidate{Owner: owner, Reservation: reservation}
		m := gateway.Mapping{Interface: string(gw.Spec.Interface), Family: string(t.family), Mode: access.mode, Protocol: a.Protocol,
			ExternalPort: a.External, TargetAddress: ip.String(), TargetPort: a.Service}
		// A denied candidate must not disclose VIP-derived mode details.
		switch {
		case access.mode == "Firewall" && access.firewall == Allowed:
			if reason := t.directBlock(ip); reason != "" {
				reject(reason)
				continue
			}
			m.AddressType, m.ExternalAddress = "Direct", m.TargetAddress
		case access.mode == "DNAT" && access.dnat != Excluded && group.Name == "":
			reject("WaitingGroup")
			continue
		case access.mode == "DNAT" && access.dnat == Allowed:
			if group.Mode == "Dynamic" || len(group.Addresses) != 1 {
				reject("UnsupportedFeature")
				c.Count = max(1, len(group.Addresses))
				continue
			}
			cand.Owner.GroupID, cand.Group = groupID, group.Name
			m.AddressType, m.ExternalAddress = "Static", string(group.Addresses[0])
		case access.mode == "" && (access.dnat == Allowed || access.firewall == Allowed):
			reject("NoMatchingMode")
			continue
		default:
			reject("Denied")
			continue
		}
		*budget--
		if *budget < 0 {
			return Choice{Reason: "CapacityExceeded"}
		}
		item, err := Identify(cand.Owner, m)
		if err != nil {
			reject("IdentityUnknown")
			continue
		}
		cand.Mapping = item
		cand.PortError = portErrors[portErrorKey{ip, int32(a.Service), a.Protocol}]
		c.Options = append(c.Options, cand)
	}
	if len(c.Options) > 0 && c.Reason != "IdentityUnknown" {
		c.Reason, c.Count = "", 1
	} else if c.Reason == "WaitingVIP" {
		c.missing = &missingVIP{owner: owner, groupID: groupID}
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
		d := parseSelectors(g, p, nil)
		ports := max(1, d.service.count, d.external.count)
		total += int64(max(1, d.width())) * int64(max(1, len(d.protocols))) * int64(ports)
		if total > 1<<30 {
			return 1 << 30
		}
	}
	return total
}
