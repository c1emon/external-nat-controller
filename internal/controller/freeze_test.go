package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"testing"
)

func TestGroupNamedLikeOtherID(t *testing.T) {
	g := new(api.NATGateway)
	g.Status.ExternalIPGroups = []api.GroupIdentity{{Name: "a", GroupID: "b"}, {Name: "b", GroupID: "c"}}
	g.Status.Frozen = []string{"b"}
	freezeControls(g)
	if g.Status.FreezeControls[2].Action != "Freeze" || g.Status.FreezeControls[3].Action != "Unfreeze" {
		t.Fatal("ambiguous scope")
	}
}

func TestModeFreezeAndGroupProtection(t *testing.T) {
	g := dualSlots().Gateway
	wall := g.DeepCopy()
	wall.Spec.IPv6.Rules[0].Mode = "Firewall"
	for _, scope := range []string{"*", "Firewall", "six", "public"} {
		g.Status.Frozen = []string{scope}
		wall.Status.Frozen = []string{scope}
		if frozenChange(*g, wall.Spec) != (scope == "*" || scope == "Firewall") ||
			frozenChange(*wall, g.Spec) != (scope == "*" || scope == "six") || frozenChange(*g, g.Spec) {
			t.Fatal("wrong mode freeze scope", scope)
		}
	}
	v := new(responsibility)
	v.Mapping.Mode = "Firewall"
	db := inventory{"app": {journal: journal{Gateway: "edge", Entries: map[string]*responsibility{"id": v}}}}
	changed := map[api.GroupName]bool{"six": true}
	if db.protects("edge", false, changed) || !db.protects("edge", true, changed) {
		t.Fatal("Direct journal must protect only the gateway")
	}
	v.Unscoped = true
	if !db.protects("edge", false, changed) {
		t.Fatal("unscoped risk lost")
	}
	v.Unscoped, v.Mapping.Mode, v.Group = false, "DNAT", "six"
	if !db.protects("edge", false, changed) {
		t.Fatal("named group risk lost")
	}
}

func TestFreezeScopes(t *testing.T) {
	g := new(api.NATGateway)
	g.Status.ExternalIPGroups = []api.GroupIdentity{{Name: "wan", GroupID: "one"}}
	freezeControls(g)
	group := api.GroupName("wan")
	yes := true
	act := func(index int) api.NATGatewayActionSpec {
		v := g.Status.FreezeControls[index]
		s := api.NATGatewayActionSpec{Action: v.Action, ConfirmationID: api.ActionID(v.ConfirmationID)}
		if index == 2 {
			s.Group = &group
		}
		if index == 1 {
			s.Firewall = &yes
		}
		return s
	}
	all, wall, one := act(0), act(1), act(2)
	if !changeFreeze(g, all) || changeFreeze(g, all) || !changeFreeze(g, one) || !changeFreeze(g, wall) || !changeFreeze(g, act(0)) || len(g.Status.Frozen) != 2 || changeFreeze(g, all) {
		t.Fatal("scopes or stale ID")
	}
	stale := act(2)
	g.Status.ExternalIPGroups[0].GroupID = "two"
	freezeControls(g)
	if changeFreeze(g, stale) || !changeFreeze(g, act(2)) || len(g.Status.Frozen) != 1 {
		t.Fatal("group replaced")
	}
}
