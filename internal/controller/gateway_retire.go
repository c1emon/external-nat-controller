package controller

import (
	"context"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (e *Engine) requestRetirement(ctx context.Context, g *api.NATGateway, x *api.NATGatewayAction) error {
	if g != nil && g.Status.Retiring && g.Status.RetirementUID == string(x.UID) {
		return e.running(ctx, x, "CheckingReferences")
	}
	if e.writer == nil || g == nil || g.DeletionTimestamp != nil || g.Status.GatewayUID != string(g.UID) || !g.Status.Paused || g.Status.Retired ||
		g.Status.PendingAction != "" || g.Status.Isolation != nil || !slices.ContainsFunc(g.Status.Incidents, func(i api.PauseIncident) bool { return i.ID == string(x.Spec.IncidentID) }) ||
		slices.ContainsFunc(g.Status.Incidents, func(i api.PauseIncident) bool { return i.ActionUID != "" }) || g.Status.Retiring && g.Status.RetirementUID != string(x.UID) {
		return e.reject(ctx, x, "RetirementBlocked")
	}
	prev := g.DeepCopy().Status
	g.Status.Retiring = true
	g.Status.RetirementScope = incidentScope(g.Status.Incidents)
	g.Status.RetirementUID = string(x.UID)
	if err := e.save(ctx, g, prev); err != nil {
		return err
	}
	return e.running(ctx, x, "CheckingReferences")
}

func (c *cycle) finishRetirement(ctx context.Context) error {
	g := c.batch.Gateway
	if g == nil {
		return nil
	}
	if !g.Status.Retiring {
		return c.finishDeviceRetirement(ctx, g)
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
	s.RetirementScope = nil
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

func incidentScope(items []api.PauseIncident) []string {
	var ids []string
	for _, x := range items {
		ids = append(ids, x.ID)
	}
	slices.Sort(ids)
	return ids
}

func (c *cycle) retirementClear(ctx context.Context) (bool, error) {
	g := c.batch.Gateway
	s := g.Status
	f := c.input.Facts
	if s.DeviceRetiring && !deviceRetirementEvidence(f) {
		return false, nil
	}
	if !s.Paused || len(s.Incidents) == 0 || !slices.Equal(s.RetirementScope, incidentScope(s.Incidents)) || s.PendingRound != "" || s.Isolation != nil || f.InvalidatedRead || !clearView(f.Observation) || !f.Status.Protection.Complete || len(f.Observation.Mappings) > 0 {
		return false, nil
	}
	return c.retirementDrained(ctx, g)
}

func reportsRetirement(p gateway.Protection) bool {
	return p.Retiring != nil && *p.Retiring
}

func pairedRetirementRead(f mapping.Facts) bool {
	if f.Failed || f.InvalidatedRead || f.Additional != nil || !gateway.ValidVersion(f.Revision) ||
		f.Status.Revision == nil || *f.Status.Revision != f.Revision ||
		f.Observation.Revision == nil || *f.Observation.Revision != f.Revision ||
		!clearView(f.Observation) {
		return false
	}
	for _, p := range []gateway.Protection{f.Status.Protection, f.Observation.Protection} {
		if !p.Complete || !reportsRetirement(p) {
			return false
		}
	}
	return true
}

// DeviceRetiring is a sticky safety lock. Only the current, complete device
// read can confirm local retirement. An incident still requires explicit Retire.
func deviceRetirementEvidence(f mapping.Facts) bool {
	if !pairedRetirementRead(f) || len(f.Observation.Mappings) != 0 ||
		len(f.Status.Protection.Incidents) != 0 || len(f.Observation.Protection.Incidents) != 0 {
		return false
	}
	u := f.Status.Usage
	return u.Mappings != nil && *u.Mappings == 0 && u.Endpoints != nil && *u.Endpoints == 0
}

func (c *cycle) finishDeviceRetirement(ctx context.Context, g *api.NATGateway) error {
	s := &g.Status
	if !s.DeviceRetiring || s.Retired || !c.writeEnabled || !c.usable || g.DeletionTimestamp != nil ||
		!slices.Contains(s.Frozen, "*") || s.Paused || len(s.Incidents) != 0 || s.Isolation != nil ||
		s.RetirementUID != "" || len(s.RetirementScope) != 0 || s.PendingRound != "" || s.PendingAction != "" ||
		s.ClaimDrainBlocked || len(s.UnsafeEndpoints) != 0 || until(s.AllUntil).After(time.Now()) ||
		until(s.WriteUntil).After(time.Now()) || !deviceRetirementEvidence(c.input.Facts) {
		return nil
	}
	ok, err := c.retirementDrained(ctx, g)
	if err != nil || !ok {
		return err
	}
	prev := g.DeepCopy().Status
	s.Retired = true
	c.requeueWithin(time.Second)
	return c.save(ctx, g, prev)
}

func (c *cycle) retirementDrained(ctx context.Context, g *api.NATGateway) (bool, error) {
	s := g.Status
	for _, r := range c.db {
		if r.Gateway == g.Name && len(r.Entries) > 0 {
			return false, nil
		}
	}
	if !c.noReferences(ctx, *g, true, nil) {
		return false, nil
	}
	var actions api.NATGatewayActionList
	var reservations claim.VIPReservationClaimList
	if !c.claimReady(ctx, c.db) {
		return false, errSync
	}
	lists := []client.ObjectList{&actions}
	if c.ClaimAccess {
		lists = append(lists, &reservations)
	}
	for _, l := range lists {
		if err := c.Reader.List(ctx, l); err != nil {
			return false, err
		}
	}
	for _, a := range actions.Items {
		if string(a.Spec.Gateway) == g.Name && string(a.UID) != s.RetirementUID && !completed(a.Status) {
			return false, nil
		}
	}
	for _, r := range reservations.Items {
		if r.Spec.Requester == c.Controller && r.Annotations[purpose] == g.Name {
			return false, nil
		}
	}
	return c.sameRecords(ctx, c.db) && c.writeCurrent(ctx), nil
}

func (e *Engine) finishGateway(ctx context.Context, g *api.NATGateway, db inventory) error {
	if g == nil || g.DeletionTimestamp == nil || !hasNATFinalizer(g) {
		return nil
	}
	for _, r := range db {
		if r.Gateway == g.Name && len(r.Entries) > 0 {
			return nil
		}
	}
	if locked(g.Status) || until(g.Status.AllUntil).After(time.Now()) || until(g.Status.WriteUntil).After(time.Now()) || !e.sameRecords(ctx, db) {
		return nil
	}
	return e.mark(ctx, g, false)
}
