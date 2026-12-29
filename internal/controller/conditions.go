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
	gatewayConditions(g, f, g.Generation, false)
}

// Before a possible write, persist only restrictions. The observation may
// authorize cleanup but cannot publish a recovery, revision or capacity.
func retainGatewayRestrictions(g *api.NATGateway, f mapping.Facts, generation int64) {
	if generation != g.Generation {
		// A delayed closure still owns its incidents, never a clean bill of
		// health or permission to clear risks for the newer specification.
		f.InvalidatedRead = true
	}
	captureIncidents(g, f)
	trackUnsafe(g, f)
	gatewayConditions(g, f, generation, true)
}

func gatewayConditions(g *api.NATGateway, f mapping.Facts, generation int64, negativeOnly bool) {
	s, c := &g.Status, f.Capabilities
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
		meta.SetStatusCondition(&s.Conditions, v.Condition{Type: name, Status: state, Reason: reason, ObservedGeneration: generation})
	}
	connected := c.Compatibility != ""
	confirmed := s.ConfirmedBy != "" && s.Connection == connection(g.Spec) && s.GatewayUID == string(g.UID)
	permissions := slices.Contains(c.Permissions, "Read") && slices.Contains(c.Permissions, "Write")
	inhibited := false
	for _, p := range []gateway.Protection{f.Status.Protection, f.Observation.Protection} {
		if p.EmergencyDisabled != nil && *p.EmergencyDisabled {
			inhibited = true
		}
	}
	disabled := s.DeviceRetiring || inhibited || !confirmed || s.Paused || s.Retired || s.Retiring || connected && (!permissions || c.Compatibility != "Full")
	ok := connected && !f.Failed && !f.InvalidatedRead && f.Reason != "GatewayUnknown" && f.Reason != "ProtectionUnknown" && !disabled &&
		gatewayProtectionActive(f.Status.Protection) && gatewayProtectionActive(f.Observation.Protection) && f.Status.Health == "Ready"
	if negativeOnly {
		if s.Paused {
			set("Paused", true, true)
		}
		if !ok {
			set("Ready", false, disabled)
			if f.Reason != "" && generation == g.Generation {
				s.Reason = f.Reason
			}
		}
		return
	}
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
	set("Ready", ok, ok || disabled)
}
