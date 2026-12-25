package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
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
func (c *cycle) run(ctx context.Context, cl *gateway.Client, f mapping.Facts) error {
	g := c.batch.Gateway
	if !c.current(ctx) || !c.sameRecords(ctx, c.db) {
		for _, r := range c.db {
			if r.Gateway != g.Name {
				continue
			}
			for _, v := range r.Entries {
				p := v.prior()
				v.History = mapping.Contrary(p.Intent, f.Observation, p.Evidence).History()
			}
			if err := c.changedRecord(ctx, r); err != nil {
				return err
			}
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
			if v.Base == "" || v.Withdrawn {
				continue
			}
			v.inspect(f.Observation, eligible(q, v, f, plans, c.snap.Current) && c.protected(ctx, v))
			v.withdraw(f.Observation, c.writer.check(ctx))
			if !v.Withdrawn && (v.Cleaning || v.Op != nil && v.Op.Pending && v.Version == "" && v.Op.Kind == "Create") {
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
		if v == nil || v.Cleaning || v.Reservation != p.Reservation || !c.protected(ctx, v) {
			continue
		}
		q := c.request(r.AppUID)
		if q.App == nil || !eligible(q, v, f, plans, c.snap.Current) {
			continue
		}
		return c.send(ctx, cl, g, q.App, v, f, check)
	}
	return nil
}
func (c *cycle) exit(ctx context.Context, f mapping.Facts) error {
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
	if clearView(f.Observation) {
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
