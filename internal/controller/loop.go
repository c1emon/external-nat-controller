package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"time"
)

type cycle struct {
	submitted bool
	*Engine
	batch Batch
	db    inventory
	input mapping.Input
	snap  Snapshot
	refs  *authVersions
}

func (c *cycle) current(ctx context.Context) bool {
	return c.writer.check(ctx) && c.Engine.current(ctx, c.batch, c.input, c.snap, true) && c.refs.current(ctx, c.Engine, c.batch.Gateway)
}
func (c *cycle) request(uid string) mapping.Request {
	for _, q := range c.input.Requests {
		if string(q.App.UID) == uid {
			return q
		}
	}
	return mapping.Request{}
}

// Account local withdrawals before depending on a management request.
func (c *cycle) local(ctx context.Context) error {
	if err := c.refresh(ctx, c.db); err != nil {
		return err
	}
	for _, r := range c.db {
		if r.Gateway != c.batch.Name {
			continue
		}
		q := c.request(r.AppUID)
		for _, v := range r.Entries {
			if c.input.Invalid(q, v.prior()) {
				v.Cleaning = true
			}
			if !v.Cleaning && v.Base == "" && v.Reservation == "Cooperative" {
				x, err := c.reservation(ctx, v.Candidate)
				if err == nil && x != nil && v.matches(x) && x.DeletionTimestamp != nil {
					v.Cleaning = true
				}
			}
			v.withdraw(gateway.Observation{}, false)
		}
		if err := c.changedRecord(ctx, r); err != nil {
			return err
		}
	}
	return nil
}
func observedRisk(o gateway.Observation) bool {
	if len(o.Risks) != 0 {
		return true
	}
	for _, d := range o.Mappings {
		if len(d.Deviations) != 0 {
			return true
		}
	}
	return false
}

func (v *responsibility) checkRisk(f mapping.Facts, current bool) {
	o := f.Observation
	if f.InvalidatedRead || observedRisk(o) || f.Additional != nil && observedRisk(*f.Additional) {
		v.RiskUnknown = true
		return
	}
	if !current || !v.risky() || o.Revision == nil || *o.Revision != f.Revision || !gateway.ValidVersion(f.Revision) ||
		!clearView(o) || !protected(o.Protection) {
		return
	}
	for _, op := range []*operation{v.CreateOp, v.Op} {
		if op != nil && (gateway.Compare(f.Revision, op.Expected) < 0 || op.Revision != "" && gateway.Compare(f.Revision, op.Revision) < 0) {
			return
		}
	}
	if v.Version != "" && gateway.Compare(f.Revision, v.Version) < 0 {
		return
	}
	v.RiskUnknown = false
	v.Risks = nil
}

func (c *cycle) run(ctx context.Context, cl *gateway.Client, f mapping.Facts) error {
	g := c.batch.Gateway
	if f.InvalidatedRead || !c.current(ctx) || !c.sameRecords(ctx, c.db) {
		for _, r := range c.db {
			if r.Gateway != g.Name {
				continue
			}
			for _, v := range r.Entries {
				v.checkRisk(f, false)
				if f.Additional != nil {
					v.negative(*f.Additional)
				}
				v.negative(f.Observation)
			}
			if err := c.changedRecord(ctx, r); err != nil {
				return err
			}
		}
		if f.InvalidatedRead {
			// Publish the retained negatives even if every read changes
			// revision. The caller discards all positive facts and skips exit.
			return nil
		}
		return errSync
	}
	c.input.Facts = f
	plans := roundPlans(c.input)
	var remove *responsibility
	for _, r := range c.db {
		if r.Gateway != g.Name {
			continue
		}
		q := c.request(r.AppUID)
		for _, v := range r.Entries {
			v.checkRisk(f, true)
			if v.Base == "" || v.Withdrawn {
				continue
			}
			if f.Additional != nil {
				v.negative(*f.Additional)
			}
			v.inspect(f.Observation, eligible(q, v, f, plans, c.snap.Current) && c.protected(ctx, v))
			v.withdraw(f.Observation, c.writer.check(ctx))
			if !v.Withdrawn && (v.Cleaning || v.needsFence()) && !v.deleteDelayed() {
				remove = v
			}
		}
		if err := c.changedRecord(ctx, r); err != nil {
			return err
		}
	}
	check := func() bool { return c.current(ctx) }
	if remove != nil {
		return c.send(ctx, cl, g, nil, remove, f, check)
	}
	if !clearView(f.Observation) {
		return nil
	}
	for _, p := range plans {
		if p.Action != mapping.Add {
			continue
		}
		r := c.db[p.Owner.MappingUID]
		if r == nil {
			continue
		}
		v := r.Entries[p.Mapping.MappingID]
		if v == nil || v.RetryAfter.After(time.Now()) || v.Cleaning || v.Reservation != p.Reservation || !c.protected(ctx, v) {
			continue
		}
		q := c.request(r.AppUID)
		if q.App == nil || !eligible(q, v, f, plans, c.snap.Current) {
			continue
		}
		if err := c.send(ctx, cl, g, q.App, v, f, check); err != nil || c.submitted || v.Rejection != "RequestTooLarge" {
			return err
		}
	}
	return nil
}
func (c *cycle) exit(ctx context.Context, f mapping.Facts) error {
	if f.InvalidatedRead {
		return nil
	}
	for _, r := range c.db {
		if r.Gateway != c.batch.Name {
			continue
		}
		for _, v := range r.Entries {
			if !v.Withdrawn {
				continue
			}
			renew := func() bool {
				q := c.request(r.AppUID)
				if q.App == nil || !started(q.App, r) || !c.snap.Current || !c.current(ctx) {
					return false
				}
				for _, choice := range q.Choices {
					x, why := choice.Select(f.Decisions)
					if why == "" && x.Reservation == "Cooperative" && x.Mapping.MappingID == v.Mapping.MappingID {
						return true
					}
				}
				return false
			}
			if err := c.handoff(ctx, c.db, r, v, f.Observation, renew); err != nil {
				return err
			}
		}
	}
	if clearView(f.Observation) || c.batch.Gateway == nil || c.batch.Gateway.DeletionTimestamp != nil {
		if err := c.released(ctx, c.db, c.batch.Name); err != nil {
			return err
		}
	}
	return c.finishGateway(ctx, c.batch.Gateway, c.db)
}
func (c *cycle) preparePlan(ctx context.Context, a *api.NATMapping, p mapping.Plan) error {
	return c.prepare(ctx, c.db, a, p, func() bool { return c.current(ctx) && c.sameRecords(ctx, c.db) })
}
func (c *cycle) send(ctx context.Context, cl *gateway.Client, g *api.NATGateway, a *api.NATMapping, v *responsibility, f mapping.Facts, check func() bool) error {
	before := cl.BeforeSend
	cl.BeforeSend = func(ctx context.Context) bool {
		if !before(ctx) {
			return false
		}
		c.submitted = true
		return true
	}
	defer func() { cl.BeforeSend = before }()
	return c.submit(ctx, cl, g, c.db, a, v, f, check)
}

// Best effort before any management request. A failed status update must
// never discard the cleanup decision or postpone an independently safe delete.
func (c *cycle) invalidate(ctx context.Context) {
	for _, q := range c.input.Requests {
		a := q.App
		if len(a.Status.Mappings) == 0 && len(a.Status.Decisions) == 0 {
			continue
		}
		reason := q.Reason
		if a.DeletionTimestamp != nil && reason == "" {
			reason = "Withdrawn"
		}
		if rec := c.db[string(a.UID)]; rec != nil && reason == "" {
			for _, m := range a.Status.Mappings {
				if v := rec.Entries[m.MappingID]; v != nil && v.Cleaning {
					reason = "Cleaning"
					break
				}
			}
		}
		if reason == "" {
			continue
		}
		copy := a.DeepCopy()
		copy.Status.Mappings = nil
		copy.Status.Decisions = nil
		copy.Status.ObservedGeneration = a.Generation
		copy.Status.Reason = reason
		copy.Status.Eligible = "False"
		if reason == "PolicyUnknown" || reason == "DependencyUnknown" || reason == "ServiceUnknown" {
			copy.Status.Eligible = "Unknown"
		}
		if c.Client.Status().Update(ctx, copy) == nil {
			*a = *copy
		}
	}
}
