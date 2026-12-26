package controller

import (
	"context"
	"time"

	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func (c *cycle) publishPlans(ctx context.Context, onPlans func(string, []mapping.Plan)) error {
	c.input.Now = time.Now()
	plans := c.input.Plans()
	if !c.dependenciesCurrent(ctx, c.batch, c.input, c.snap, c.usable) || !c.refs.current(ctx, c.Engine, c.batch.Gateway) {
		return errSync
	}
	for _, r := range c.input.Requests {
		if err := c.publishRequest(ctx, r, plans); err != nil {
			return err
		}
	}
	if onPlans != nil {
		onPlans(c.batch.Name, plans)
	}
	return nil
}

func (c *cycle) publishRequest(ctx context.Context, r mapping.Request, plans []mapping.Plan) error {
	a := r.App
	if c.writer != nil && a.DeletionTimestamp != nil && a.Status.StartedUID == "" && protectedObject(a) {
		return c.abort(ctx, a, c.db)
	}
	if !c.writeEnabled {
		return c.publishStatus(ctx, a, mapping.Public(r, plans))
	}
	if c.batch.Gateway != nil && c.snap.Current {
		if err := c.prepareAdditions(ctx, &r, plans); err != nil {
			return err
		}
	}
	if a.DeletionTimestamp != nil && a.Status.StartedUID != "" {
		rec := c.db[string(a.UID)]
		if rec == nil || len(rec.Entries) == 0 {
			return c.complete(ctx, a, c.db)
		}
	}
	status := c.results(ctx, r, plans, c.db, c.input.Facts, c.snap.Current)
	c.publicReviews(&status, r)
	return c.publishStatus(ctx, a, status)
}

func (c *cycle) prepareAdditions(ctx context.Context, r *mapping.Request, plans []mapping.Plan) error {
	for _, p := range plans {
		if p.Action != mapping.Add || p.Owner.MappingUID != string(r.App.UID) {
			continue
		}
		size := check.Size(*r)
		if !c.capacity(ctx, r.App, size) {
			r.Reason = "CapacityExceeded"
			return nil
		}
		if err := c.start(ctx, r.App, c.batch.Gateway, c.db, size); err != nil {
			return err
		}
		if err := c.preparePlan(ctx, r.App, p); err != nil {
			return err
		}
	}
	return nil
}
