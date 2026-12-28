package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrProtocol    = errors.New("invalid gateway message")
	idPattern      = regexp.MustCompile("^[a-zA-Z0-9._-]{1,128}$")
	versionPattern = regexp.MustCompile("^(0|[1-9][0-9]*)$")
	directRange    = netip.MustParsePrefix("2000::/3")
	directExcluded = []netip.Prefix{
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
	}
)

func one(v string, values ...string) bool { return slices.Contains(values, v) }
func ValidVersion(v string) bool          { return versionPattern.MatchString(v) }
func Compare(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}
func textOK(s string) bool {
	return s != "" && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (p Profile) Matches(m Mapping) bool {
	return p.Family == m.Family && p.Protocol == m.Protocol && p.Mode == m.Mode && p.AddressType == m.AddressType
}

func (c Capabilities) Supports(m Mapping) bool {
	return slices.ContainsFunc(c.Profiles, func(p Profile) bool { return p.Matches(m) })
}

// ParseAddress accepts ordinary IPv4 and IPv6 literals. Mapped addresses
// and scoped IPv6 addresses cannot identify independent NAT endpoints.
func ParseAddress(s string) netip.Addr {
	a, e := netip.ParseAddr(s)
	if e != nil || a.Zone() != "" || a.Is4In6() {
		return netip.Addr{}
	}
	return a
}

// DirectAddress mirrors the plugin's IPv6 GlobalUnicast category. Observed
// endpoints and deviations still need to preserve ineligible addresses.
func DirectAddress(a netip.Addr) bool {
	return directRange.Contains(a) && !slices.ContainsFunc(directExcluded, func(p netip.Prefix) bool { return p.Contains(a) })
}

func ip(s, family string) bool {
	a := ParseAddress(s)
	return a.IsValid() && a.Is4() == (family == "IPv4")
}
func profile(f, m, p, a string) bool {
	return one(f, "IPv4", "IPv6") && one(p, "TCP", "UDP") && (m == "DNAT" && one(a, "Static", "Dynamic") || m == "Firewall" && f == "IPv6" && a == "Direct")
}
func (m Mapping) Valid() bool {
	if !idPattern.MatchString(m.MappingID) || !textOK(m.Interface) || !profile(m.Family, m.Mode, m.Protocol, m.AddressType) || !ip(m.TargetAddress, m.Family) || m.ExternalPort == 0 || m.TargetPort == 0 {
		return false
	}
	if meta := m.Metadata; meta != nil {
		if len(meta.Owner) > 128 || len(meta.Description) > 256 || !textOK("x"+meta.Owner+meta.Description) {
			return false
		}
	}
	switch m.AddressType {
	case "Dynamic":
		return m.ExternalAddress == ""
	case "Direct":
		a := ParseAddress(m.TargetAddress)
		return DirectAddress(a) && a == ParseAddress(m.ExternalAddress) && m.ExternalPort == m.TargetPort
	}
	return ip(m.ExternalAddress, m.Family)
}

// Decode validates the exact required field names before zero values can
// conceal omission. Pointer fields without omitzero require a key even for null.
func Decode(data []byte, out any, request bool) error {
	var opts []json.Options
	if request {
		opts = append(opts, json.RejectUnknownMembers(true))
	}
	if json.Unmarshal(data, out, opts...) != nil || !shape(data, reflect.TypeOf(out).Elem()) {
		return ErrProtocol
	}
	return nil
}

func shape(raw jsontext.Value, t reflect.Type) bool {
	if t == reflect.TypeFor[jsontext.Value]() {
		return true
	}
	if t.Kind() == reflect.Pointer {
		return string(raw) == "null" || shape(raw, t.Elem())
	}
	if string(raw) == "null" {
		return false
	}
	switch t.Kind() {
	case reflect.Struct:
		if t.PkgPath() == "time" {
			return true
		}
		var obj map[string]jsontext.Value
		if json.Unmarshal(raw, &obj) != nil {
			return false
		}
		if t == reflect.TypeFor[Mapping]() {
			if _, ok := obj["externalAddress"]; ok {
				var kind string
				if json.Unmarshal(obj["addressType"], &kind) != nil || kind == "Dynamic" {
					return false
				}
			}
		}
		for field := range t.Fields() {
			if field.Anonymous {
				if !shape(raw, field.Type) {
					return false
				}
				continue
			}
			key, _, optional := strings.Cut(field.Tag.Get("json"), ",")
			v, ok := obj[key]
			if !ok && optional {
				continue
			}
			if !ok || optional && string(v) == "null" || !shape(v, field.Type) {
				return false
			}
		}
	case reflect.Slice:
		var list []jsontext.Value
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, item := range list {
			if !shape(item, t.Elem()) {
				return false
			}
		}
	}
	return true
}

func unique[T comparable](items []T) bool {
	seen := map[T]bool{}
	for _, v := range items {
		if seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}
func subset(items []string, choices ...string) bool {
	for _, v := range items {
		if !one(v, choices...) {
			return false
		}
	}
	return unique(items)
}
func (l Limits) valid() bool { return l.MaxBatch > 0 && l.MaxRequestBytes > 0 }
func (c Capabilities) valid() bool {
	if !one(c.Compatibility, "Full", "CleanupOnly", "Unsupported") || !subset(c.Permissions, "Read", "Write") || !c.Limits.valid() || !textOK(c.PluginVersion) || !textOK(c.PlatformVersion) {
		return false
	}
	for _, p := range c.Profiles {
		if !profile(p.Family, p.Mode, p.Protocol, p.AddressType) || !subset(p.MultipleExternalEntries, "Addresses", "Ports", "Combined") ||
			p.Mode == "Firewall" && len(p.MultipleExternalEntries) != 0 {
			return false
		}
	}
	return true
}
func category(s string) bool { return one(s, "GlobalUnicast", "Private", "Shared", "ULA") }
func (p Protection) valid() bool {
	if p.Complete && (p.EmergencyDisabled == nil || p.Retiring == nil) {
		return false
	}
	seen := map[string]bool{}
	for _, i := range p.Incidents {
		if !textOK(i.EventID) || seen[i.EventID] || !textOK(i.Reason) || !ids(i.MappingIDs) {
			return false
		}
		seen[i.EventID] = true
	}
	return true
}
func ids(list []string) bool {
	for _, id := range list {
		if !idPattern.MatchString(id) {
			return false
		}
	}
	return unique(list)
}
func deviations(ds []Deviation) bool {
	for _, d := range ds {
		if !one(d.Withdrawal, "Pending", "Verified", "Unknown") || d.EndpointVersion != nil && !ValidVersion(*d.EndpointVersion) || d.Protocol != nil && !one(*d.Protocol, "TCP", "UDP") || d.ExternalPort != nil && *d.ExternalPort == 0 || d.TargetPort != nil && *d.TargetPort == 0 {
			return false
		}
		for _, a := range []*string{d.Address, d.TargetAddress} {
			if a != nil && !ip(*a, "IPv4") && !ip(*a, "IPv6") {
				return false
			}
		}
	}
	return true
}
func risks(rs []Risk) bool {
	for _, r := range rs {
		if !one(r.Scope, "Mappings", "Gateway") || (r.Scope == "Gateway") != (len(r.MappingIDs) == 0) || !ids(r.MappingIDs) || !textOK(r.Reason) || !deviations(r.Deviations) {
			return false
		}
	}
	return true
}
func (o Observation) Valid() bool {
	if !o.Protection.valid() || !risks(o.Risks) {
		return false
	}
	seen := map[string]bool{}
	for _, d := range o.Mappings {
		m := d.Mapping
		if seen[m.MappingID] || !m.Valid() || !ValidVersion(d.BaseRevision) || !ValidVersion(d.MappingVersion) || Compare(d.MappingVersion, d.BaseRevision) <= 0 || !one(d.Phase, "Active", "Paused", "Stopped", "Deleting") || !deviations(d.Deviations) {
			return false
		}
		seen[m.MappingID] = true
		if o.Revision != nil && Compare(d.MappingVersion, *o.Revision) > 0 {
			return false
		}
		type key struct {
			ip      netip.Addr
			version string
		}
		attempted := map[netip.Addr]bool{}
		versions := map[key]bool{}
		for _, e := range d.Endpoints {
			addr, _ := netip.ParseAddr(e.Address)
			k := key{addr, e.EndpointVersion}
			if versions[k] {
				return false
			}
			versions[k], attempted[addr] = true, true
			if !ip(e.Address, m.Family) || !category(e.Category) || !ValidVersion(e.EndpointVersion) || Compare(e.EndpointVersion, d.MappingVersion) < 0 || o.Revision != nil && Compare(e.EndpointVersion, *o.Revision) > 0 {
				return false
			}
			if !one(e.Commit.Result, "Pending", "Succeeded", "Failed", "Unknown") || (e.Commit.Result == "Succeeded") != (e.Commit.AppliedAt != nil) || !one(e.Runtime.Result, "Match", "Missing", "Mismatch", "Unknown") || e.Runtime.Result != "Unknown" && e.Runtime.CheckedAt == nil {
				return false
			}
		}
		for _, w := range d.Waiting {
			addr := ParseAddress(w.Address)
			// Only Dynamic can wait for one address while attempting another.
			if m.AddressType != "Dynamic" && (addr != ParseAddress(m.ExternalAddress) || len(d.Endpoints) != 0) {
				return false
			}
			if attempted[addr] || !ip(w.Address, m.Family) || !textOK(w.Reason) {
				return false
			}
			attempted[addr] = true
		}
	}
	return true
}
func (i Interfaces) valid(q []Query) bool {
	seen := map[Query]bool{}
	for _, s := range i.Interfaces {
		if !s.Query.valid() || seen[s.Query] || !one(s.State, "Ready", "NotReady", "Unknown") || len(q) > 0 && !slices.Contains(q, s.Query) {
			return false
		}
		seen[s.Query] = true
		available := false
		for _, a := range s.Addresses {
			if !ip(a.Address, s.Family) || !category(a.Category) || !one(a.State, "Available", "Stabilizing") {
				return false
			}
			available = available || a.State == "Available"
		}
		if s.State != "Unknown" && (s.State == "Ready") != available {
			return false
		}
	}
	return len(q) == 0 || len(q) == len(seen)
}
func (q Query) valid() bool { return textOK(q.Interface) && one(q.Family, "IPv4", "IPv6") }
