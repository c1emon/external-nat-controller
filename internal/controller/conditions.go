package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/api/meta"
	v "k8s.io/apimachinery/pkg/apis/meta/v1"
	"slices"
)

func management(g *api.NATGateway, f mapping.Facts) {
	s := &g.Status
	c := f.Capabilities
	if len(f.Status.Protection.Incidents)+len(f.Observation.Protection.Incidents) > 0 {
		s.Paused = true
	}
	s.Reason = f.Reason
	s.Compatibility = c.Compatibility
	s.Revision = f.Revision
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
	ok := connected && !f.Failed && f.Reason != "GatewayUnknown" && !disabled && protected(f.Status.Protection) && protected(f.Observation.Protection) && f.Status.Health == "Ready"
	set("Ready", ok, ok || disabled)
}
