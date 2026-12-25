package admission

import (
	"encoding/json/v2"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	m "external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"net/netip"
	"strings"
	"time"
)

func present(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case string:
		return t != ""
	case []any:
		for _, x := range t {
			if !present(x) {
				return false
			}
		}
	case map[string]any:
		for _, x := range t {
			if !present(x) {
				return false
			}
		}
	}
	return true
}
func Valid(raw []byte, kind string) bool {
	var obj struct {
		Spec map[string]any `json:"spec"`
	}
	if json.Unmarshal(raw, &obj) != nil || obj.Spec == nil || !present(obj.Spec) {
		return false
	}
	data, _ := json.Marshal(obj.Spec)
	decode := func(v any) bool { return json.Unmarshal(data, v, json.RejectUnknownMembers(true)) == nil }
	switch kind {
	case "NATMapping":
		var s api.NATMappingSpec
		if !decode(&s) || len(s.Mappings) == 0 || !name(s.Gateway) || !label(s.ServiceRef.Name) || s.ServiceRef.Namespace != "" && !label(s.ServiceRef.Namespace) {
			return false
		}
		names := map[api.GroupName]bool{}
		for _, g := range s.Mappings {
			if g.Name != "" && names[g.Name] {
				return false
			}
			names[g.Name] = true
			if g.IPs != nil && g.Families != nil || g.IPs != nil && len(g.IPs) == 0 || g.Families != nil && len(g.Families) == 0 || g.Protocols != nil && len(g.Protocols) == 0 {
				return false
			}
			for _, ip := range g.IPs {
				if !address(ip).IsValid() {
					return false
				}
			}
			for _, p := range g.Protocols {
				if p != "TCP" && p != "UDP" {
					return false
				}
			}
			for _, f := range g.Families {
				if f != "IPv4" && f != "IPv6" {
					return false
				}
			}
			for _, v := range []*intstr.IntOrString{g.ServicePorts, g.ExternalPorts} {
				if v != nil {
					if _, _, ok := m.Ports(v.String()); !ok {
						return false
					}
				}
			}
		}
		return true
	case "NATGateway":
		var s api.NATGatewaySpec
		return decode(&s) && gatewayValid(s)
	case "VIPReservation":
		var s api.VIPReservationSpec
		return decode(&s) && address(s.VIP).IsValid()
	case "NATGatewayAction":
		var s api.NATGatewayActionSpec
		if !decode(&s) || !name(s.Gateway) {
			return false
		}
		seen := map[api.ActionID]bool{}
		for _, x := range s.Entries {
			if seen[x.EntryID] {
				return false
			}
			seen[x.EntryID] = true
		}
		return true
	}
	return false
}
func label(s api.Name) bool { return len(validation.IsDNS1123Label(string(s))) == 0 }
func name(s api.Name) bool  { return len(validation.IsDNS1123Subdomain(string(s))) == 0 }
func address(s api.Name) netip.Addr {
	a, _ := netip.ParseAddr(string(s))
	if a.Zone() != "" || a.Is4In6() {
		return netip.Addr{}
	}
	return a
}
func gatewayValid(s api.NATGatewaySpec) bool {
	for _, v := range []api.Name{s.Host, s.TLSServerName} {
		if v != "" && !address(v).IsValid() && !name(api.Name(strings.TrimSuffix(strings.ToLower(string(v)), "."))) {
			return false
		}
	}
	if s.Host == "" || s.Interface == "" || !name(s.CredentialsRef) || s.CARef != "" && !name(s.CARef) || s.SourceIP != "" && !address(s.SourceIP).IsValid() {
		return false
	}
	times := []api.Name{s.CheckInterval}
	if s.Timeouts != nil {
		times = append(times, s.Timeouts.Read, s.Timeouts.Write)
	}
	for _, v := range times {
		if d, e := time.ParseDuration(string(v)); v != "" && (e != nil || d <= 0) {
			return false
		}
	}
	groups := map[string]bool{}
	ips := map[netip.Addr]bool{}
	counts, defaults, dynamic := map[api.Family]int{}, map[api.Family]int{}, map[api.Family]bool{}
	for _, g := range s.ExternalIPGroups {
		if groups[string(g.Name)] || !label(api.Name(g.Name)) {
			return false
		}
		groups[string(g.Name)] = true
		f := g.Family
		counts[f]++
		if g.Default {
			defaults[f]++
		}
		if g.Mode == "Dynamic" {
			if g.Addresses != nil {
				return false
			}
			dynamic[f] = true
			continue
		}
		if g.Interface != "" || len(g.Addresses) == 0 {
			return false
		}
		for _, ip := range g.Addresses {
			a := address(ip)
			if !a.IsValid() || a.Is4() != (f == "IPv4") || ips[a] {
				return false
			}
			ips[a] = true
		}
	}
	for f, n := range counts {
		if n > 1 && (defaults[f] != 1 || dynamic[f]) {
			return false
		}
	}
	for _, r := range s.Policies {
		if !m.Standalone(r.AllowedNamespaces) || !m.Standalone(r.AllowedModes) || !m.Standalone(r.AllowedProtocols) || !m.Standalone(r.AllowedVIPCIDRs) || !m.Standalone(r.AllowedExternalIPGroups) {
			return false
		}
		for _, n := range r.AllowedNamespaces {
			if n != "*" && !label(n) {
				return false
			}
		}
		for _, n := range r.AllowedExternalIPGroups {
			if n != "*" && !groups[n] {
				return false
			}
		}
		for _, v := range r.AllowedVIPCIDRs {
			if p, e := netip.ParsePrefix(string(v)); v != "*" && (e != nil || p.Addr().Is4In6()) {
				return false
			}
		}
		for _, a := range [][]intstr.IntOrString{r.AllowedServicePorts, r.AllowedExternalPorts} {
			for _, v := range a {
				if len(a) == 1 && v.String() == "*" {
					continue
				}
				if _, _, ok := m.Ports(v.String()); !ok || strings.Contains(v.String(), ",") {
					return false
				}
			}
		}
	}
	if s.IPv6 != nil {
		var prefixes []netip.Prefix
		for _, r := range s.IPv6.Rules {
			for _, v := range r.CIDRs {
				p, e := netip.ParsePrefix(string(v))
				if e != nil || !p.Addr().Is6() || p.Addr().Is4In6() {
					return false
				}
				for _, other := range prefixes {
					if p.Overlaps(other) {
						return false
					}
				}
				prefixes = append(prefixes, p)
			}
		}
	}
	return true
}
func Count(s api.NATMappingSpec, p *m.Policy) int64 {
	var total int64
	for _, g := range s.Mappings {
		n := max(len(g.Families), len(g.IPs))
		if n == 0 && p != nil {
			n = len(p.Families)
		}
		ports := 1
		for _, v := range []*intstr.IntOrString{g.ServicePorts, g.ExternalPorts} {
			if v != nil {
				x, _, _ := m.Ports(v.String())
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
