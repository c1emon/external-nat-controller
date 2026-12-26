package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"testing"
)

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
