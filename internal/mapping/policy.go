package mapping

import (
	"encoding/json/v2"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	yamlstream "go.yaml.in/yaml/v2"
	"io"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"net/netip"
	"sigs.k8s.io/yaml"
	"slices"
	"strings"
	"time"
)

type Rule struct {
	From []string `json:"from"`
	To   []string `json:"to"`
}
type Policy struct {
	Families []api.Family `json:"defaultFamilies"`
	Cross    []Rule       `json:"crossNamespaceRefs"`
	VIP      struct {
		ByClass map[string]string `json:"byClass"`
		Default string            `json:"default"`
	} `json:"vipReservation"`
	Limit     int    `json:"maxMappingsPerResource"`
	Retention string `json:"actionRetention"`
}

func ParsePolicy(s string) *Policy {
	dec := yamlstream.NewDecoder(strings.NewReader(s))
	var doc any
	if dec.Decode(&doc) != nil || !nonNull(doc) || dec.Decode(&doc) != io.EOF {
		return nil
	}
	p := Policy{Limit: 256, Retention: "168h"}
	data, e := yaml.YAMLToJSONStrict([]byte(s))
	if e != nil || json.Unmarshal(data, &p, json.RejectUnknownMembers(true)) != nil || len(p.Families) == 0 || p.Limit <= 0 {
		return nil
	}
	for _, f := range p.Families {
		if f != "IPv4" && f != "IPv6" {
			return nil
		}
	}
	if d, e := time.ParseDuration(p.Retention); e != nil || d <= 0 {
		return nil
	}
	for _, r := range p.Cross {
		for _, set := range [][]string{r.From, r.To} {
			if len(set) == 0 || !Standalone(set) {
				return nil
			}
			for _, n := range set {
				if n != "*" && len(validation.IsDNS1123Label(n)) != 0 {
					return nil
				}
			}
		}
	}
	mode := func(m string) bool { return m == "Independent" || m == "Cooperative" }
	for k, v := range p.VIP.ByClass {
		if len(validation.IsQualifiedName(k)) != 0 || !mode(v) {
			return nil
		}
	}
	if p.VIP.Default != "" && !mode(p.VIP.Default) {
		return nil
	}
	return &p
}
func Standalone[T ~string](a []T) bool { return len(a) <= 1 || !slices.Contains(a, "*") }
func matches[T ~string](a []T, x string) bool {
	return len(a) > 0 && (x == "" || slices.Contains(a, "*") || slices.Contains(a, T(x)))
}
func (p *Policy) Reference(from, to string) bool {
	if to == "" || from == to {
		return true
	}
	if p != nil {
		for _, r := range p.Cross {
			if matches(r.From, from) && matches(r.To, to) {
				return true
			}
		}
	}
	return false
}

// Ports counts an ordered expression without materializing its ranges.
func Ports(s string) (count int, first uint16, ok bool) {
	for item := range strings.SplitSeq(s, ",") {
		a, b, pair := strings.Cut(item, "-")
		lo, e := Port(a)
		if e != nil {
			return
		}
		hi := lo
		if pair {
			hi, e = Port(b)
			if e != nil || hi < lo {
				return
			}
		}
		if count == 0 {
			first = lo
		}
		count += int(hi-lo) + 1
	}
	ok = true
	return
}
func allows(a []intstr.IntOrString, p uint16) bool {
	for _, v := range a {
		s := v.String()
		if s == "*" {
			return len(a) == 1
		}
		n, lo, ok := Ports(s)
		if ok && (p == 0 || p >= lo && int(p-lo) < n) {
			return true
		}
	}
	return false
}

type Access struct {
	Namespace, Protocol, Mode, Group string
	VIP                              netip.Addr
	External, Service                uint16
}
type Match int

const (
	Excluded Match = iota
	Possible
	Allowed
)

func (a Access) Match(rules []api.Policy) Match {
	for _, r := range rules {
		if !matches(r.AllowedNamespaces, a.Namespace) || !matches(r.AllowedModes, a.Mode) || !matches(r.AllowedProtocols, a.Protocol) || a.Mode != "Firewall" && !matches(r.AllowedExternalIPGroups, a.Group) || !allows(r.AllowedExternalPorts, a.External) || !allows(r.AllowedServicePorts, a.Service) {
			continue
		}
		for _, v := range r.AllowedVIPCIDRs {
			p, e := netip.ParsePrefix(string(v))
			if v == "*" || e == nil && (!a.VIP.IsValid() || p.Contains(a.VIP)) {
				if !a.VIP.IsValid() || a.Namespace == "" || a.Mode == "" || a.Mode == "DNAT" && a.Group == "" || a.Protocol == "" || a.Service == 0 || a.External == 0 {
					return Possible
				}
				return Allowed
			}
		}
	}
	return Excluded
}

func nonNull(x any) bool {
	switch v := x.(type) {
	case nil:
		return false
	case map[any]any:
		for k, value := range v {
			if _, ok := k.(string); !ok || !nonNull(value) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !nonNull(item) {
				return false
			}
		}
	}
	return true
}

func Group(s api.NATGatewaySpec, g api.MappingGroup, f api.Family) api.ExternalIPGroup {
	var explicit *api.GroupName
	if r := g.ExternalIPGroupRefs; r != nil {
		explicit = r.IPv4
		if f == "IPv6" {
			explicit = r.IPv6
		}
	}
	var out api.ExternalIPGroup
	for _, v := range s.ExternalIPGroups {
		if v.Family != f {
			continue
		}
		if explicit != nil {
			if v.Name == *explicit {
				return v
			}
			continue
		}
		if v.Default {
			return v
		}
		out = v
	}
	return out
}
