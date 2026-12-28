package controller

import (
	"math"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/api/meta"
	v "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func management(g *api.NATGateway, f mapping.Facts) {
	s := &g.Status
	c := f.Capabilities
	captureIncidents(g, f)
	s.Reason = f.Reason
	s.Compatibility = c.Compatibility
	s.Revision = f.Revision
	s.Interfaces = interfaceStatus(s.Interfaces, f)
	s.Capacity, s.Profiles = nil, nil
	if f.Revision != "" && !f.InvalidatedRead && c.Revision != nil && f.Status.Revision != nil &&
		*c.Revision == f.Revision && *f.Status.Revision == f.Revision && c.Limits == f.Status.Limits && slices.Contains(c.Permissions, "Read") {
		for _, p := range c.Profiles {
			row := api.GatewayProfile{Family: p.Family, Mode: p.Mode, Protocol: p.Protocol, AddressType: p.AddressType}
			row.MultipleExternalEntries = append(row.MultipleExternalEntries, p.MultipleExternalEntries...)
			s.Profiles = append(s.Profiles, row)
		}
		if c.Limits.MaxMappings <= math.MaxInt64 && c.Limits.MaxEndpoints <= math.MaxInt64 {
			count := func(x *uint64) *int64 {
				if x == nil || *x > math.MaxInt64 {
					return nil
				}
				n := int64(*x)
				return &n
			}
			s.Capacity = &api.GatewayCapacity{MaxMappings: int64(c.Limits.MaxMappings), MaxEndpoints: int64(c.Limits.MaxEndpoints),
				Mappings: count(f.Status.Usage.Mappings), Endpoints: count(f.Status.Usage.Endpoints)}
		}
	}
	set := func(name string, value, known bool) {
		state := v.ConditionUnknown
		if known {
			state = v.ConditionFalse
			if value {
				state = v.ConditionTrue
			}
		}
		reason := f.Reason
		if reason == "" {
			reason = "Evaluated"
		}
		meta.SetStatusCondition(&s.Conditions, v.Condition{Type: name, Status: state, Reason: reason, ObservedGeneration: g.Generation})
	}
	connected := c.Compatibility != ""
	confirmed := s.ConfirmedBy != "" && s.Connection == connection(g.Spec) && s.GatewayUID == string(g.UID)
	permissions := slices.Contains(c.Permissions, "Read") && slices.Contains(c.Permissions, "Write")
	if len(f.Interfaces) != 0 && f.Revision != "" && !f.InvalidatedRead && slices.Contains(c.Permissions, "Read") && s.Interfaces == nil {
		meta.SetStatusCondition(&s.Conditions, v.Condition{Type: "InterfaceStatusComplete", Status: v.ConditionFalse,
			Reason: "StatusCapacityExceeded", ObservedGeneration: g.Generation})
	} else {
		meta.RemoveStatusCondition(&s.Conditions, "InterfaceStatusComplete")
	}
	set("Connected", connected && f.Reason != "GatewayUnknown", connected || f.Reason == "ConnectionInvalid")
	set("Compatible", c.Compatibility == "Full", connected)
	set("AccessConfirmed", confirmed, true)
	set("PermissionsValid", permissions, connected)
	set("Paused", s.Paused, true)
	set("Retired", s.Retired, true)
	inhibited := false
	if f.Status.Protection.Complete && f.Observation.Protection.Complete {
		s.DeviceRetiring = false
	}
	for _, p := range []gateway.Protection{f.Status.Protection, f.Observation.Protection} {
		if p.Retiring != nil && *p.Retiring {
			s.DeviceRetiring = true
		}
		if p.EmergencyDisabled != nil && *p.EmergencyDisabled || p.Retiring != nil && *p.Retiring {
			inhibited = true
		}
	}
	disabled := s.DeviceRetiring || inhibited || !confirmed || s.Paused || s.Retired || s.Retiring || connected && (!permissions || c.Compatibility != "Full") || f.Status.Protection.EmergencyDisabled != nil && *f.Status.Protection.EmergencyDisabled
	ok := connected && !f.Failed && f.Reason != "GatewayUnknown" && f.Reason != "ProtectionUnknown" && !disabled &&
		gatewayProtectionActive(f.Status.Protection) && gatewayProtectionActive(f.Observation.Protection) && f.Status.Health == "Ready"
	set("Ready", ok, ok || disabled)
}
