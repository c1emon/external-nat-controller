package controller

import (
	"context"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func (c *cycle) publishPlans(ctx context.Context, onPlans func(string, []mapping.Plan)) error {
	c.input.Now = time.Now()
	plans := c.input.Plans()
	if !c.dependenciesCurrent(ctx, c.batch, c.input, c.snap, c.usable) || !c.refs.current(ctx, c.Engine, c.batch.Gateway) {
		return errSync
	}
	// Keep request ordering: a failed status write must stop preparation
	// of subsequent requests. Only display reads share this snapshot.
	reads := statusReads{snap: c.snap}
	for _, r := range c.input.Requests {
		r = r.WithPlanCounts(plans)
		done, err := c.prepareRequest(ctx, &r, plans, reads.forget)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		var status api.NATMappingStatus
		if c.writeEnabled {
			facts := reads.collect(ctx, c.Engine, r, plans, c.db)
			status = projectStatus(r, plans, c.db, c.input.Facts, c.snap.Current, facts)
			c.publicReviews(&status, r)
		} else {
			status = mapping.Public(r, plans)
		}
		summarize(&status, r)
		if err := c.publishStatus(ctx, r.App, status); err != nil {
			return err
		}
	}
	if onPlans != nil {
		onPlans(c.batch.Name, plans)
	}
	return nil
}

// Deletion may finish the request without a normal status publication.
func (c *cycle) prepareRequest(ctx context.Context, r *mapping.Request, plans []mapping.Plan, forget func(mapping.Candidate)) (done bool, err error) {
	a := r.App
	if c.writer != nil && a.DeletionTimestamp != nil && a.Status.StartedUID == "" && hasNATFinalizer(a) {
		return true, c.abort(ctx, a, c.db)
	}
	if !c.writeEnabled {
		return false, nil
	}
	if c.batch.Gateway != nil && c.snap.Current {
		if err := c.prepareAdditions(ctx, r, plans, forget); err != nil {
			return false, err
		}
	}
	if a.DeletionTimestamp != nil && a.Status.StartedUID != "" {
		rec := c.db[string(a.UID)]
		if rec == nil || len(rec.Entries) == 0 {
			return true, c.complete(ctx, a, c.db)
		}
	}
	return false, nil
}

func (c *cycle) prepareAdditions(ctx context.Context, r *mapping.Request, plans []mapping.Plan, forget func(mapping.Candidate)) error {
	for _, p := range plans {
		if p.Action != mapping.Add || p.Owner.MappingUID != string(r.App.UID) {
			continue
		}
		size := check.Size(*r)
		if !c.capacity(ctx, r.App, size) {
			r.Reason, r.OverLimit = "CapacityExceeded", true
			return nil
		}
		if err := c.start(ctx, r.App, c.batch.Gateway, c.db, size); err != nil {
			return err
		}
		// A fresh check can see a changed receipt even when Claim identity
		// and generation are unchanged. Never reuse a pre-check observation.
		forget(p.Candidate)
		if err := c.preparePlan(ctx, r.App, p); err != nil {
			return err
		}
	}
	return nil
}
