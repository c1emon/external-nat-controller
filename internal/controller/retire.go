package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"slices"
	"time"
)

func (e *Engine) requestRetirement(ctx context.Context, g *api.NATGateway, x *api.NATGatewayAction) error {
	if g == nil || g.DeletionTimestamp != nil || g.Status.GatewayUID != string(g.UID) || !g.Status.Paused || g.Status.Retired ||
		g.Status.PendingAction != "" || g.Status.Isolation != nil || len(g.Status.Incidents) != 1 || g.Status.Incidents[0].ID != string(x.Spec.IncidentID) ||
		g.Status.Incidents[0].ActionUID != "" || g.Status.Retiring && g.Status.RetirementUID != string(x.UID) {
		return e.reject(ctx, x, "RetirementBlocked")
	}
	prev := g.DeepCopy().Status
	g.Status.Retiring = true
	g.Status.RetirementUID = string(x.UID)
	if err := e.save(ctx, g, prev); err != nil {
		return err
	}
	return e.running(ctx, x, "CheckingReferences")
}

func (c *cycle) finishRetirement(ctx context.Context) error {
	g := c.batch.Gateway
	if g == nil || !g.Status.Retiring {
		return nil
	}
	s := &g.Status
	if s.PendingAction != "" || s.RetirementUID == "" || !slices.ContainsFunc(c.batch.Actions, func(a api.NATGatewayAction) bool {
		return string(a.UID) == s.RetirementUID && !completed(a.Status) && a.Spec.Action == "Retire"
	}) {
		return errSync
	}
	ok, err := c.retirementClear(ctx)
	if err != nil {
		return err
	}
	prev := g.DeepCopy().Status
	s.Retiring = false
	s.PendingAction = s.RetirementUID
	s.RetirementUID = ""
	s.ActionReceipt = "RetirementBlocked"
	if ok {
		s.Retired = true
		s.Paused = false
		s.Incidents = nil
		s.ActionReceipt = "Retired"
	}
	c.requeueWithin(time.Second)
	return c.save(ctx, g, prev)
}

func (c *cycle) retirementClear(ctx context.Context) (bool, error) {
	g := c.batch.Gateway
	s := g.Status
	f := c.input.Facts
	if !s.Paused || len(s.Incidents) != 1 || s.PendingRound != "" || s.Isolation != nil || f.InvalidatedRead || !clearView(f.Observation) || !f.Status.Protection.Complete || len(f.Observation.Mappings) > 0 {
		return false, nil
	}
	for _, r := range c.db {
		if r.Gateway == g.Name && len(r.Entries) > 0 {
			return false, nil
		}
	}
	var apps api.NATMappingList
	var actions api.NATGatewayActionList
	var reservations api.VIPReservationList
	for _, l := range []client.ObjectList{&apps, &actions, &reservations} {
		if err := c.Reader.List(ctx, l); err != nil {
			return false, err
		}
	}
	for _, a := range apps.Items {
		if string(a.Spec.Gateway) == g.Name {
			return false, nil
		}
	}
	for _, a := range actions.Items {
		if string(a.Spec.Gateway) == g.Name && string(a.UID) != s.RetirementUID && !completed(a.Status) {
			return false, nil
		}
	}
	for _, r := range reservations.Items {
		if r.Annotations[purpose] == g.Name {
			return false, nil
		}
	}
	return c.sameRecords(ctx, c.db) && c.writeCurrent(ctx), nil
}
