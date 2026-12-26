package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"slices"
)

// Scope names cannot collide with the two reserved values (DNS labels).
func freezeControls(g *api.NATGateway) {
	s := &g.Status
	old := s.FreezeControls
	s.FreezeControls = nil
	add := func(scope, group string) {
		action := "Freeze"
		if slices.Contains(s.Frozen, scope) || group != "" && slices.Contains(s.Frozen, group) {
			action = "Unfreeze"
		}
		control := api.FreezeControl{Scope: scope, GroupID: group, Action: action}
		for _, v := range old {
			if v.Scope == scope && v.GroupID == group && v.Action == action {
				control.ConfirmationID = v.ConfirmationID
			}
		}
		if control.ConfirmationID == "" {
			control.ConfirmationID = fresh()
		}
		s.FreezeControls = append(s.FreezeControls, control)
	}
	add("*", "")
	add("Firewall", "")
	for _, v := range s.ExternalIPGroups {
		add(string(v.Name), v.GroupID)
	}
	s.Frozen = slices.DeleteFunc(slices.Clone(s.Frozen), func(scope string) bool {
		return !slices.ContainsFunc(s.FreezeControls, func(v api.FreezeControl) bool { return scope == v.Scope || scope == v.GroupID })
	})
}

func changeFreeze(g *api.NATGateway, spec api.NATGatewayActionSpec) bool {
	scope := "*"
	if spec.Group != nil {
		scope = string(*spec.Group)
	} else if spec.Firewall != nil {
		scope = "Firewall"
	}
	s := &g.Status
	for _, v := range s.FreezeControls {
		if v.Scope != scope || v.Action != spec.Action || v.ConfirmationID == "" || v.ConfirmationID != string(spec.ConfirmationID) {
			continue
		}
		if v.Action == "Freeze" {
			s.Frozen = append(slices.Clone(s.Frozen), scope)
		} else {
			s.Frozen = slices.DeleteFunc(slices.Clone(s.Frozen), func(x string) bool { return x == scope || x == v.GroupID })
		}
		freezeControls(g)
		return true
	}
	return false
}
