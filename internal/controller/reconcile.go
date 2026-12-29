package controller

import (
	"context"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type cycle struct {
	serialized   bool
	writeEnabled bool
	usable       bool
	submitted    bool
	retryErr     error
	after        time.Duration
	observedAt   time.Time
	*Engine
	batch Batch
	db    inventory
	input mapping.Input
	snap  Snapshot
	refs  *authVersions
}

func (e *Engine) process(ctx context.Context, b Batch, o Options) (after time.Duration, failure error) {
	// Keep global policy and Claim work. Only unstarted actions can require
	// a local rejection on an unselected gateway.
	unselected := o.ManagedGateway != "" && b.Name != "" && b.Name != o.ManagedGateway
	if unselected && (b.CleanupOnly || e.writer == nil || len(b.Actions) == 0) {
		return 0, nil
	}
	selected := e.metrics != nil && b.Name != "" && b.Name == o.ManagedGateway
	var db inventory
	if e.writer != nil {
		e.serial.Lock()
		defer e.serial.Unlock()
		c, done, err := e.writer.enter(ctx)
		if err != nil {
			return 0, err
		}
		defer done()
		ctx = c
		if selected && b.Gateway == nil {
			e.metrics.state.clear()
		}
		defer func() {
			if selected && failure != nil {
				e.metrics.reconcileFailures.Inc()
				e.metrics.state.invalidate(b.Gateway)
			}
			if failure != nil && e.writer.check(ctx) {
				e.redactDenied(ctx, b)
			}
		}()
		if !e.writer.check(ctx) {
			return 0, errSync
		}
		db, err = e.recoverFor(ctx, o.ManagedGateway)
		if err != nil {
			return 0, err
		}
		if o.ManagedGateway != "" {
			if err := e.checkSelection(ctx, o.ManagedGateway, db); err != nil {
				return 0, err
			}
			if unselected {
				return 0, e.rejectUnselected(ctx, b.Actions)
			}
		}
	}

	snap, err := e.recoverPolicyAndCheckBindings(ctx, b, db, o.History)
	if err != nil {
		return 0, err
	}
	if b.Name == "" {
		if e.writer != nil && e.ClaimAccess {
			if e.watchReady() {
				if err := e.finalizeReleasedClaims(ctx, db, ""); err != nil {
					return 0, err
				}
				if err := e.resetClaims(ctx, db, e.claimsDrained); err != nil {
					return 0, err
				}
			}
			return 30 * time.Second, nil
		}
		if !snap.Current && snap.Source != "" {
			return 30 * time.Second, nil
		}
		return 0, nil
	}
	c := &cycle{Engine: e, batch: b, db: db, snap: snap, refs: &authVersions{},
		serialized:   e.writer != nil,
		writeEnabled: e.writer != nil && (b.Name == o.ManagedGateway || b.Name == o.writeGateway || slices.Contains(o.writeGateways, b.Name)),
		input:        mapping.Input{Gateway: b.Gateway, Current: snap.Current, PolicyVersion: snap.Version, Old: db.Prior(b.Name)},
	}
	if o.History != nil {
		c.input.Old = o.History.Prior(b.Name)
	}
	after, failure = c.reconcile(ctx, o.OnPlans)
	if selected && b.Gateway != nil {
		e.metrics.state.observe(c, failure)
	}
	return after, failure
}

func (e *Engine) recoverPolicyAndCheckBindings(ctx context.Context, b Batch, db inventory, history History) (Snapshot, error) {
	accounted := true
	snap := e.sync(ctx, func(s Snapshot) bool {
		if history != nil {
			return history.CanReplace(s)
		}
		accounted = e.revoke(ctx, db, s)
		return accounted
	})
	if !accounted || !e.revoke(ctx, db, snap) {
		return Snapshot{}, errSync
	}
	for _, r := range db {
		if r.Gateway == b.Name && len(r.Entries) > 0 && (b.Gateway == nil || r.GatewayUID != string(b.Gateway.UID) || r.Connection != connection(b.Gateway.Spec)) {
			return Snapshot{}, errSync
		}
	}
	return snap, nil
}

// The protected path records local withdrawals before contacting the
// gateway. Never publish or hand off from the round that sent a write.
func (c *cycle) reconcile(ctx context.Context, onPlans func(string, []mapping.Plan)) (time.Duration, error) {
	if err := c.resolveBatch(ctx); err != nil {
		return 0, err
	}
	if done, err := c.offlineExit(ctx); err != nil || done {
		return time.Second, err
	}
	if err := c.runManagementRound(ctx); err != nil {
		return 0, err
	}
	if c.submitted {
		if c.retryErr != nil {
			return 0, c.retryErr
		}
		return time.Second, nil
	}
	g := c.batch.Gateway
	if c.writer != nil && !c.writeEnabled && g != nil && g.DeletionTimestamp != nil {
		return time.Second, c.finishGateway(ctx, g, c.db)
	}
	if err := c.updateManagement(ctx); err != nil {
		return 0, err
	}
	// Device observation may have taken several request timeouts. Recheck
	// before processing receipts, renewals or new journal preparations.
	if c.writeEnabled && c.retryErr == nil && !c.batch.CleanupOnly && !c.admissionAllowed(ctx) {
		c.batch.CleanupOnly = true
	}
	if c.writer != nil && c.retryErr == nil && !c.batch.CleanupOnly {
		if err := c.finishRetirement(ctx); err != nil {
			return 0, err
		}
	}
	if c.writeEnabled {
		if c.retryErr != nil {
			return 0, c.retryErr
		}
		if !c.batch.CleanupOnly {
			if err := c.cleanupActions(ctx); err != nil {
				return 0, err
			}
		}
		if err := c.exit(ctx, c.input.Facts); err != nil {
			return 0, err
		}
		c.input.Old = c.db.Prior(c.batch.Name)
		c.requeueWithin(30 * time.Second)
	}
	if err := c.publishPlans(ctx, onPlans); err != nil {
		return 0, err
	}
	if c.retryErr != nil {
		return 0, c.retryErr
	}
	if c.writeEnabled {
		c.saveSources(ctx)
	}
	return c.after, nil
}

func (c *cycle) resolveBatch(ctx context.Context) error {
	if err := c.resolveGateway(ctx); err != nil {
		return err
	}
	// Keep detecting old terms, but never consume an isolation confirmation
	// or any other management intent without an available admission path.
	if !c.batch.CleanupOnly && slices.ContainsFunc(c.batch.Actions, func(a api.NATGatewayAction) bool {
		return !completed(a.Status)
	}) && !c.admissionAllowed(ctx) {
		c.batch.CleanupOnly = true
	}
	if c.batch.CleanupOnly {
		c.batch.Actions = nil
	}
	if c.writer != nil && c.batch.Gateway != nil {
		if err := c.isolate(ctx); err != nil {
			return err
		}
	}
	if !c.batch.CleanupOnly {
		if err := c.actions(ctx, c.batch.Gateway, c.batch.Actions, c.usable); err != nil {
			return err
		}
	}
	for i := range c.batch.Mappings {
		r := c.resolve(ctx, &c.batch.Mappings[i], c.input.Gateway, c.snap.Policy)
		c.input.Requests = append(c.input.Requests, r)
	}
	if !c.writeEnabled {
		return nil
	}
	if !c.dependenciesCurrent(ctx, c.batch, c.input, c.snap, c.usable) {
		return errSync
	}
	if err := c.local(ctx); err != nil {
		return err
	}
	c.input.Old = c.db.Prior(c.batch.Name)
	c.invalidate(ctx)
	return nil
}

func (c *cycle) resolveGateway(ctx context.Context) error {
	g := c.batch.Gateway
	if g == nil || g.DeletionTimestamp != nil {
		c.probeFailures.Delete(c.batch.Name)
	}
	if g == nil {
		var live api.NATGateway
		if err := c.Reader.Get(ctx, client.ObjectKey{Name: c.batch.Name}, &live); err == nil || client.IgnoreNotFound(err) != nil {
			return errSync
		}
		c.input.Facts.Reason = "WaitingGateway"
		return nil
	}
	if g.DeletionTimestamp != nil {
		c.input.Facts.Reason = "Deleting"
		return nil
	}
	valid, err := check.Historical(ctx, c.Reader, g, "NATGateway")
	if err != nil {
		return err
	}
	if !valid {
		c.input.Facts.Reason = "InvalidGateway"
		c.input.Gateway = nil
		return nil
	}
	if c.batch.CleanupOnly && (!hasNATFinalizer(g) || g.Status.GatewayUID != string(g.UID) || g.Status.Connection != connection(g.Spec)) {
		c.input.Facts.Reason = "AdmissionUnavailable"
		c.input.Gateway = nil
		return nil
	}
	if c.writer != nil {
		if err := c.mark(ctx, g, true); err != nil {
			return err
		}
	}
	prev := g.Status
	identity(g)
	if err := c.save(ctx, g, prev); err != nil {
		return err
	}
	if g.Status.Retired {
		c.input.Facts.Reason = "Retired"
		return nil
	}
	c.usable, err = endpointAvailable(ctx, c.Reader, g)
	if err != nil {
		return err
	}
	if !c.usable {
		c.input.Facts.Reason = "EndpointConflict"
	}
	c.after, _ = time.ParseDuration(string(g.Spec.CheckInterval))
	return nil
}

// On a management failure discard optimistic local state. Read-only
// reconciliation may still publish local decisions before retrying.
func (c *cycle) fallback(ctx context.Context, expected meta.ObjectMeta, cause error) error {
	c.retryErr = cause
	c.input.Facts = mapping.Facts{Reason: "ManagementUnknown"}
	*c.refs = authVersions{}
	g := c.batch.Gateway
	var live api.NATGateway
	if c.Reader.Get(ctx, client.ObjectKey{Name: expected.Name}, &live) != nil || live.UID != expected.UID || live.Generation != expected.Generation {
		return errSync
	}
	*g = live
	return nil
}

func (c *cycle) runManagementRound(ctx context.Context) error {
	if !c.usable {
		return nil
	}
	g := c.batch.Gateway
	var run onRound
	if c.writeEnabled {
		run = func(cl *gateway.Client, f mapping.Facts) error { return c.run(ctx, cl, f) }
	}
	// Serialize all recovery, registration and closure updates. Only
	// release the journal lock for network reads on independent gateways.
	read := func(d *probeDiagnostic, ctx context.Context, r reads, requests []mapping.Request) mapping.Facts {
		if c.serialized {
			c.serial.Unlock()
			defer c.serial.Lock()
		}
		f := d.probe(ctx, r, requests)
		c.observedAt = d.observedAt
		return f
	}
	// Closing a round can replace *g with a later generation. All resolved
	// requests still belong to the gateway that entered management.
	expected := g.ObjectMeta
	facts, err := c.manage(ctx, g, c.input.Requests, c.refs, run, read)
	if err != nil {
		return c.fallback(ctx, expected, err)
	}
	if !c.refs.current(ctx, c.Engine, g) {
		return c.fallback(ctx, expected, errSync)
	}
	if facts.InvalidatedRead {
		prev := g.DeepCopy().Status
		captureIncidents(g, facts)
		if err := c.save(ctx, g, prev); err != nil {
			return err
		}
		facts = mapping.Facts{InvalidatedRead: true, Reason: "GatewayUnknown", Capabilities: facts.Capabilities}
		c.after = time.Second
	}
	c.input.Facts = facts
	return nil
}

func (c *cycle) updateManagement(ctx context.Context) error {
	g := c.batch.Gateway
	if c.retryErr == nil && g != nil && g.DeletionTimestamp == nil {
		expected := g.ObjectMeta
		prev := g.DeepCopy().Status
		management(g, c.input.Facts)
		if err := c.save(ctx, g, prev); err != nil {
			if err := c.fallback(ctx, expected, err); err != nil {
				return err
			}
		}
		for _, deadline := range []time.Time{until(g.Status.AllUntil), until(g.Status.WriteUntil)} {
			if d := time.Until(deadline); d > 0 {
				c.requeueWithin(d)
			}
		}
	}
	if !c.snap.Current && c.snap.Source != "" {
		c.requeueWithin(30 * time.Second)
	}
	return nil
}

func (c *cycle) requeueWithin(limit time.Duration) {
	if c.after <= 0 || c.after > limit {
		c.after = limit
	}
}
