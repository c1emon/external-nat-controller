package mapping

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/netip"
	"slices"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
)

type Candidate struct {
	Owner       Owner
	Mapping     gateway.Mapping
	PortError   bool `json:"-"` // Recomputed from current Service status during selection.
	Reservation string
	Group       api.GroupName
}

// A name survives selector edits. The digest also distinguishes anonymous
// declarations (and differently written groups with the same name).
func groupSource(g api.MappingGroup) string {
	b, err := json.Marshal(g)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return string(g.Name) + "/" + hex.EncodeToString(sum[:])
}

func preferSource(original, next, current string) bool {
	if next == current || current == original && original != "" {
		return false
	}
	if next == original && original != "" {
		return true
	}
	name, _, _ := strings.Cut(original, "/")
	if name != "" {
		n, c := strings.HasPrefix(next, name+"/"), strings.HasPrefix(current, name+"/")
		if n != c {
			return n
		}
	}
	// A missing hint or a removed original has no unique match. Pick one
	// reproducibly without using the current position as its identity.
	return next < current
}

type Choice struct {
	Index int
	// Display attribution only. Every option came from this declaration.
	Source string
	// Only explicit selectors and locally authorized candidates are public.
	Family                         string
	Protocol                       string
	ExternalPort, TargetPort       uint16
	ExternalAddress, TargetAddress string
	Options                        []Candidate
	Reason                         string
	Count                          int
	missing                        *missingVIP
	scope                          *selectedTarget
	variableWidth                  bool // Direct and multi-address DNAT are both possible
}

// A missing VIP is never an option for checks or writes. Keep just the
// resolved scope needed to recognize authorized cleanup of the same slot.
type missingVIP struct {
	owner   Owner
	groupID string
}

func (c Choice) MissingTarget(g *api.NATGateway, old Candidate) bool {
	x := c.missing
	return x != nil && c.scope.authorizedMember(g, x.owner, x.groupID, old)
}

func groupInterface(spec api.NATGatewaySpec, group api.ExternalIPGroup) string {
	if group.Mode == "Dynamic" && group.Interface != "" {
		return string(group.Interface)
	}
	return string(spec.Interface)
}

func groupMember(spec api.NATGatewaySpec, group api.ExternalIPGroup, m gateway.Mapping) bool {
	if string(group.Family) != m.Family || groupInterface(spec, group) != m.Interface {
		return false
	}
	if group.Mode == "Dynamic" {
		return group.Addresses == nil && m.AddressType == "Dynamic" && m.ExternalAddress == ""
	}
	return m.AddressType == "Static" && hasAddress(group.Addresses, m.ExternalAddress)
}

func (t selectedTarget) authorizedMember(g *api.NATGateway, owner Owner, groupID string, old Candidate) bool {
	if g == nil {
		return false
	}
	a, m := t.dnat, old.Mapping
	vip, err := netip.ParseAddr(m.TargetAddress)
	if err != nil || a.VIP.IsValid() && a.VIP != vip || string(t.family) != m.Family || a.Protocol != m.Protocol || a.External != m.ExternalPort || a.Service != m.TargetPort {
		return false
	}
	if m.Mode == "Firewall" {
		if string(g.Spec.Interface) != m.Interface || t.directBlock(vip) != "" || !sameAddress(m.TargetAddress, m.ExternalAddress) {
			return false
		}
		a.Mode, a.Group = "Firewall", ""
	} else {
		if groupID == "" || !groupMember(g.Spec, t.group, m) {
			return false
		}
		owner.GroupID = groupID
	}
	a.VIP = vip
	return owner == old.Owner && EntryMode(g.Spec, vip) == m.Mode && a.Match(g.Spec.Policies) == Allowed
}

type Request struct {
	App             *api.NATMapping
	Gateway         *api.NATGateway
	Service         *core.Service
	Policy          *Policy
	Reason          string
	Choices         []Choice
	OverLimit       bool
	LogicalCount    int64
	CountLowerBound bool
}

// Independent of the policy limit, bound both temporary VIP candidates
// and public result slots. No prefix of a truncated request can compete.
const MaxChoices = 4096

func (p *Policy) MappingLimit() int {
	if p == nil || p.Limit <= 0 {
		return 256
	}
	return p.Limit
}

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

func (r *Request) exceedCapacity(incomplete bool) {
	r.Choices = nil
	r.OverLimit, r.CountLowerBound = true, incomplete
	r.Reason = "CapacityExceeded"
}

// The visible request is a lower bound even when we stop resolving early.
// Replace each placeholder with the inferred protocols and then with the
// authorized members. Neither competing VIPs nor denied groups add members.
func (r *Request) Resolve() {
	r.Choices = nil
	r.LogicalCount = Count(r.App.Spec, r.Policy)
	r.OverLimit, r.CountLowerBound = false, false
	defer func() {
		r.OverLimit = r.OverLimit || r.LogicalCount > int64(r.Policy.MappingLimit())
	}()
	if !r.Policy.Reference(r.App.Namespace, string(r.App.Spec.ServiceRef.Namespace)) {
		r.Reason = "ReferenceDenied"
		if r.Policy == nil {
			r.Reason = "PolicyUnknown"
		}
		return
	}
	switch r.Reason {
	case "", "CapacityExceeded", "WaitingService", "WaitingGateway", "NotLoadBalancer":
		r.Reason = ""
	default:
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
	if r.LogicalCount > MaxChoices {
		r.exceedCapacity(true)
		return
	}

	budget := MaxChoices
	ports := indexPorts(r.Service)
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
		group := parseSelectors(g, r.Policy, r.Service)
		if group.mismatchedPorts() {
			r.Choices = append(r.Choices, Choice{Index: i, Count: 1, Reason: "PortCountMismatch"})
			continue
		}
		source := groupSource(g)
		for d := range group.pairs(ports) {
			if len(g.Protocols) == 0 && len(d.protocols) > 1 {
				r.LogicalCount += int64(len(d.protocols)-1) * int64(max(1, d.width()))
				if r.LogicalCount > MaxChoices {
					r.exceedCapacity(true)
					return
				}
			}
			protocols := d.protocols
			if len(protocols) == 0 {
				protocols = []api.Protocol{""}
			}
			for _, proto := range protocols {
				reason := ""
				switch {
				case d.service.port == 0:
					reason = "AmbiguousPort"
				case proto != "" && proto != "TCP" && proto != "UDP":
					reason = "UnsupportedFeature"
				case proto == "" || !slices.Contains(ports[d.service.port], proto):
					reason = "MissingPort"
				case d.width() == 0:
					reason = "PolicyUnknown"
				}
				if d.width() == 0 {
					r.Choices = append(r.Choices, d.visible(i, "", netip.Addr{}, string(proto), reason))
					continue
				}
				for f, ip := range d.targets() {
					c := d.visible(i, f, ip, string(proto), reason)
					if reason != "" {
						r.Choices = append(r.Choices, c)
						continue
					}
					t := d.target(r.App.Namespace, r.Gateway.Spec, f, ip, string(proto))
					c.Source = source
					if !r.resolveTarget(t, c, errors, &budget) {
						r.exceedCapacity(true)
						return
					}
				}
			}
		}
	}
	if budget < 0 {
		r.exceedCapacity(r.CountLowerBound)
	}
}

func (d selectors) visible(i int, f api.Family, ip netip.Addr, protocol, reason string) Choice {
	c := Choice{Index: i, Count: 1, Reason: reason}
	if len(d.raw.Protocols) > 0 {
		c.Protocol = protocol
	}
	if len(d.raw.Families)+len(d.raw.IPs) > 0 {
		c.Family = string(f)
	}
	if ip.IsValid() {
		c.TargetAddress = ip.String()
	}
	if d.raw.ServicePorts != nil {
		c.TargetPort = d.service.port
	}
	if d.raw.ExternalPorts != nil || d.raw.ServicePorts != nil {
		c.ExternalPort = d.external.port
	}
	return c
}

func (r Request) owner() Owner {
	o := Owner{MappingUID: string(r.App.UID), GatewayUID: string(r.Gateway.UID), ServiceUID: string(r.Service.UID)}
	if r.Service.Spec.LoadBalancerClass != nil {
		o.Class = *r.Service.Spec.LoadBalancerClass
	}
	return o
}

func lookupGroupID(g *api.NATGateway, group api.GroupName) string {
	for _, id := range g.Status.ExternalIPGroups {
		if id.Name == group {
			return id.GroupID
		}
	}
	return ""
}

// All static members of one target share a scope. The planner must select
// one VIP for the whole scope even when members have different check results.
func (r *Request) resolveTarget(t selectedTarget, base Choice, portErrors map[portErrorKey]bool, budget *int) bool {
	gw, svc := r.Gateway, r.Service
	group, a := t.group, t.dnat
	owner := r.owner()
	groupID := lookupGroupID(gw, group.Name)
	reservation := r.Policy.ReservationMode(owner.Class)
	base.scope = &t
	choices := []Choice{base}
	static, direct := false, false
	// Several rejected VIPs can share a result. Keep the same diagnostic
	// regardless of the order in which the Service published them.
	failures := []string{"WaitingVIP", "Denied", "NoMatchingMode", "FirewallAddressIneligible", "FirewallGroupForbidden", "FirewallPortMismatch", "WaitingGroup", "UnsupportedFeature", "IdentityUnknown"}
	failure := "WaitingVIP"
	reject := func(reason string) {
		if slices.Index(failures, reason) > slices.Index(failures, failure) {
			failure = reason
		}
	}
	for ip := range t.vips(svc) {
		access := t.permissions(gw.Spec, ip)
		cand := Candidate{Owner: owner, Reservation: reservation}
		m := gateway.Mapping{Interface: string(gw.Spec.Interface), Family: string(t.family), Mode: access.mode, Protocol: a.Protocol,
			ExternalPort: a.External, TargetAddress: ip.String(), TargetPort: a.Service}
		// A denied candidate must not disclose VIP-derived mode details.
		members := 1
		switch {
		case access.mode == "Firewall" && access.firewall == Allowed:
			if reason := t.directBlock(ip); reason != "" {
				reject(reason)
				continue
			}
			m.AddressType, m.ExternalAddress = "Direct", m.TargetAddress
			direct = true
		case access.mode == "DNAT" && access.dnat != Excluded && group.Name == "":
			reject("WaitingGroup")
			continue
		case access.mode == "DNAT" && access.dnat == Allowed:
			cand.Owner.GroupID, cand.Group = groupID, group.Name
			if group.Mode == "Dynamic" && group.Addresses == nil {
				m.AddressType, m.Interface = "Dynamic", groupInterface(gw.Spec, group)
				break
			}
			if group.Mode == "Dynamic" || len(group.Addresses) == 0 {
				reject("UnsupportedFeature")
				continue
			}
			m.AddressType = "Static"
			members = len(group.Addresses)
			if !static {
				static = true
				for members <= *budget && len(choices) < members {
					choices = append(choices, base)
				}
			}
		case access.mode == "" && (access.dnat == Allowed || access.firewall == Allowed):
			reject("NoMatchingMode")
			continue
		default:
			reject("Denied")
			continue
		}
		if members > *budget {
			// Exhausting the candidate budget stops materialization but
			// not logical counting. A Direct alternative can affect width.
			*budget = -1
			if t.family == "IPv4" || a.VIP.IsValid() || static && direct {
				break
			}
			continue
		}
		*budget -= members
		cand.PortError = portErrors[portErrorKey{ip, int32(a.Service), a.Protocol}]
		for j := range members {
			if m.AddressType == "Static" {
				m.ExternalAddress = string(group.Addresses[j])
			}
			item, err := Identify(cand.Owner, m)
			if err != nil {
				reject("IdentityUnknown")
				continue
			}
			cand.Mapping = item
			choices[j].Options = append(choices[j].Options, cand)
		}
	}
	if static && len(group.Addresses) > 1 {
		if direct {
			// A successful Direct selection occupies just one slot. Admit
			// the proven minimum and settle the width after device checks.
			r.CountLowerBound = true
			choices[0].variableWidth = true
		} else {
			r.LogicalCount += int64(len(group.Addresses) - 1)
			if r.LogicalCount > MaxChoices {
				return false
			}
		}
	}
	if *budget < 0 || len(r.Choices)+len(choices) > MaxChoices {
		*budget = -1
		return true
	}
	for i := range choices {
		c := &choices[i]
		switch {
		case failure == "IdentityUnknown":
			c.Reason = failure
		case len(c.Options) > 0:
			c.Family, c.Protocol = string(t.family), a.Protocol
			c.ExternalPort, c.TargetPort = a.External, a.Service
			m := c.Options[0].Mapping
			if len(c.Options) == 1 {
				c.TargetAddress = m.TargetAddress
			}
			if len(c.Options) == 1 || !slices.ContainsFunc(c.Options, func(o Candidate) bool { return o.Mapping.ExternalAddress != m.ExternalAddress }) {
				c.ExternalAddress = m.ExternalAddress
			}
		case failure == "WaitingVIP":
			c.Reason = failure
			c.missing = &missingVIP{owner: owner, groupID: groupID}
		default:
			c.Reason = failure
		}
	}
	r.Choices = append(r.Choices, choices...)
	return true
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
		n := int64(1)
		if !d.mismatchedPorts() {
			for _, dim := range []int{d.width(), len(d.protocols), d.service.count} {
				if int64(dim) > (1<<30-total)/n {
					return 1 << 30
				}
				n *= int64(max(1, dim))
			}
		}
		total += n
		if total >= 1<<30 {
			return 1 << 30
		}
	}
	return total
}
