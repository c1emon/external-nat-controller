package controller

import (
	"context"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func (c *cycle) publishPlans(ctx context.Context, onPlans func(string, []mapping.Plan)) error {
	c.input.Now = time.Now()
	var capacity func(mapping.RequestPlan) bool
	if c.writeEnabled {
		capacity = c.requestFits
	}
	plans, requests := c.input.PlanRequests(capacity)
	if !c.dependenciesCurrent(ctx, c.batch, c.input, c.snap, c.usable) || !c.refs.current(ctx, c.Engine, c.batch.Gateway) {
		return errSync
	}
	// Keep request ordering: a failed status write must stop preparation
	// of subsequent requests. Only display reads share this snapshot.
	reads := statusReads{snap: c.snap}
	for _, request := range c.input.Requests {
		q := requests[string(request.App.UID)]
		done, err := c.prepareRequest(ctx, &q, reads.forget)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		r := q.Request
		var status api.NATMappingStatus
		if c.writeEnabled {
			lookup := reads.forRequest(ctx, c.Engine, r, c.db)
			status = projectStatus(q, c.db, c.input.Facts, c.snap.Current, lookup)
			c.publicReviews(&status, r)
		} else {
			status = mapping.Public(r, q.Rows)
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
func (c *cycle) prepareRequest(ctx context.Context, r *mapping.RequestPlan, forget func(mapping.Candidate)) (done bool, err error) {
	a := r.App
	if c.writer != nil && a.DeletionTimestamp != nil && a.Status.StartedUID == "" && hasNATFinalizer(a) {
		return true, c.abort(ctx, a, c.db)
	}
	if !c.writeEnabled {
		return false, nil
	}
	if !c.batch.CleanupOnly && c.batch.Gateway != nil && c.snap.Current {
		if err := c.prepareAdditions(ctx, r, forget); err != nil {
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

func (c *cycle) prepareAdditions(ctx context.Context, r *mapping.RequestPlan, forget func(mapping.Candidate)) error {
	if r.OverLimit || r.Reason != "" {
		return nil
	}
	var slots int64
	for _, p := range r.Rows {
		if p.Action != mapping.Add || p.Owner.MappingUID != string(r.App.UID) {
			continue
		}
		if slots == 0 {
			slots = requestSlots(*r, c.db[p.Owner.MappingUID])
			if err := c.start(ctx, r.App, c.batch.Gateway, c.db, slots); err != nil {
				return err
			}
		}
		// A fresh check can see a changed receipt even when Claim identity
		// and generation are unchanged. Never reuse a pre-check observation.
		forget(p.Candidate)
		if err := c.preparePlan(ctx, r.App, p, slots); err != nil {
			if err == errCapacity {
				r.OverLimit = true
				return nil
			}
			return err
		}
	}
	return nil
}
