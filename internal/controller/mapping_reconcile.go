package controller

import (
	"context"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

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
	if err := c.refreshClaims(ctx, c.db); err != nil {
		return err
	}
	for _, r := range c.db {
		if r.Gateway != c.batch.Name {
			continue
		}
		q := c.request(r.AppUID)
		for _, v := range r.Entries {
			// Remember a mode switch even if the policy flips back during
			// withdrawal or the LB invalidates the Claim concurrently.
			if g := c.input.Gateway; g != nil && v.Reservation == "Cooperative" && v.Mapping.Family == "IPv6" {
				mode := mapping.EntryMode(g.Spec, gateway.ParseAddress(v.Mapping.TargetAddress))
				if mode != v.Mapping.Mode {
					r.Format, v.ModeChanged = 2, true
				}
			}
			if v.ModeChanged || v.unusedIndependent(c.snap) || c.input.Invalid(q, v.prior()) {
				v.Cleaning = true
			}
			if !v.Cleaning && v.Base == "" && v.Reservation == "Cooperative" {
				x, err := c.lookupClaim(ctx, v.Candidate)
				if err == nil && x != nil && v.matchesClaim(x) && x.DeletionTimestamp != nil {
					v.Cleaning = true
				}
			}
			v.withdraw(gateway.Observation{}, false)
		}
		r.rememberSources(q)
		if err := c.changedRecord(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// A withdrawn reservation that never reached device dispatch has no
// management dependency. Do not bypass device evidence for any other item.
func (c *cycle) offlineExit(ctx context.Context) (bool, error) {
	if !c.writeEnabled || !c.ClaimAccess || c.batch.Gateway != nil && c.batch.Gateway.Status.PendingRound != "" {
		return false, nil
	}
	for _, q := range c.input.Requests {
		a := q.App
		r := c.db[string(a.UID)]
		if r != nil {
			for _, v := range r.Entries {
				if v.Reservation != "Cooperative" || !v.Withdrawn || !v.Cleaning || v.Base != "" || v.Version != "" || v.Op != nil || v.CreateOp != nil || v.Review != nil || v.risky() || v.Creating || v.Invalidated && !v.ModeChanged && a.DeletionTimestamp == nil {
					continue
				}
				if err := c.handoffReservation(ctx, c.db, r, v, gateway.Observation{}, nil); err != nil {
					return false, err
				}
			}
		}
		if a.DeletionTimestamp != nil && hasNATFinalizer(a) && a.Status.StartedUID == string(a.UID) && (r == nil || len(r.Entries) == 0) {
			if !c.writer.check(ctx) || !c.sameRecords(ctx, c.db) {
				return false, errSync
			}
			// Completion changes the batch. Reload it before any further work.
			return true, c.complete(ctx, a, c.db)
		}
	}
	return false, nil
}

func (c *cycle) run(ctx context.Context, cl *gateway.Client, f mapping.Facts) error {
	g := c.batch.Gateway
	prev := g.DeepCopy().Status
	captureIncidents(g, f)
	trackUnsafe(g, f)
	if err := c.save(ctx, g, prev); err != nil {
		return err
	}
	if f.InvalidatedRead || !c.writeCurrent(ctx) || !c.sameRecords(ctx, c.db) {
		if err := c.retainNegatives(ctx, f); err != nil {
			return err
		}
		if f.InvalidatedRead {
			// Publish the retained negatives even if every read changes
			// revision. The caller discards all positive facts and skips exit.
			return nil
		}
		return errSync
	}
	c.input.Facts = f
	requests := c.roundPlans()
	remove, err := c.observeEntries(ctx, f, requests)
	if err != nil {
		return err
	}
	check := func() bool { return c.writeCurrent(ctx) }
	if len(remove) > 0 {
		return c.send(ctx, cl, g, remove, f, check)
	}
	if g.Status.Paused {
		return c.resume(ctx, cl, f)
	}
	if !clearView(f.Observation) {
		return nil
	}
	var writes []submission
	for _, request := range c.input.Requests {
		q := requests[string(request.App.UID)]
		r := c.db[string(q.App.UID)]
		if r == nil || q.Reason != "" {
			continue
		}
		expanded := requestSlots(q, r)
		checked := make(map[int64]bool, 2)
		for _, p := range q.Rows {
			if p.Action != mapping.Add && p.Reason != "Existing" {
				continue
			}
			v := r.Entries[p.Mapping.MappingID]
			if v == nil || v.RetryAfter.After(time.Now()) || v.Cleaning || v.Reservation != p.Reservation {
				continue
			}
			slots := expanded
			if p.Reason == "Existing" {
				// Restore can only address the selected, already owned stopped
				// version. A lost reply must stay recoverable during a resize.
				if !v.restorable(f) || v.Op.RetryAfter.After(time.Now()) {
					continue
				}
				slots = int64(len(r.Entries))
			} else if q.OverLimit || v.Version != "" {
				continue
			}
			candidate := *v
			if v.sameRestore(f) {
				candidate.Op = nil
			}
			if !eligible(q, &candidate, f, c.snap.Current) {
				continue
			}
			if _, ok := checked[slots]; !ok {
				// Observation may have grown this journal since planning.
				checked[slots] = fits(q.App, r, slots)
			}
			if !checked[slots] || !c.canUseReservation(ctx, v) {
				continue
			}
			writes = append(writes, submission{app: q.App, entry: v, slots: slots})
		}
	}
	return c.send(ctx, cl, g, writes, f, check)
}

func (c *cycle) retainNegatives(ctx context.Context, f mapping.Facts) error {
	for _, r := range c.db {
		if r.Gateway != c.batch.Gateway.Name {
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

	return nil
}

// Persist evidence for the whole gateway before choosing a single wire request.
// A pending deletion takes precedence over all additions.
func (c *cycle) observeEntries(ctx context.Context, f mapping.Facts, requests map[string]mapping.RequestPlan) ([]submission, error) {
	var remove []submission
	for _, r := range c.db {
		if r.Gateway != c.batch.Gateway.Name {
			continue
		}
		q := requests[r.AppUID]
		for _, v := range r.Entries {
			v.checkRisk(f, true)
			if v.deniedPreparation(f) {
				v.Cleaning = true
				v.withdraw(f.Observation, false)
			}
			if v.Base == "" || v.Withdrawn {
				continue
			}
			if f.Additional != nil {
				v.negative(*f.Additional)
			}
			v.inspect(f.Observation, eligible(q, v, f, c.snap.Current) && c.reservationReason(ctx, v, false) == "")
			v.withdraw(f.Observation, c.writer.check(ctx))
			if v.Review != nil && v.Review.ConfirmedBy == "" && (!v.reviewable() || v.Review.EntryID != v.entryID()) {
				v.Review = nil
			}
			if !v.Withdrawn && (v.Cleaning || v.needsFence()) && !v.deleteDelayed() {
				remove = append(remove, submission{entry: v})
			}
		}
		if err := c.changedRecord(ctx, r); err != nil {
			return nil, err
		}
	}

	return remove, nil
}

func (c *cycle) exit(ctx context.Context, f mapping.Facts) error {
	if f.InvalidatedRead || c.batch.Gateway != nil && c.batch.Gateway.Status.PendingRound != "" {
		return nil
	}
	// Elect one still-wanted, bound reference per endpoint before dropping
	// any journal entries. Drain its peers first, including other Secrets.
	var receivers map[string]*responsibility
	for _, r := range c.db {
		if r.Gateway != c.batch.Name {
			continue
		}
		for _, v := range r.Entries {
			if !v.Withdrawn || v.Review != nil && v.Review.ConfirmedBy != "" && !v.Review.Reported {
				continue
			}
			if v.Invalidated && !v.ModeChanged {
				if receivers == nil {
					receivers = c.renewalReceivers(f)
				}
				receiver := receivers[endpointName(v.Candidate)]
				if receiver == v || receiver == nil && c.awaitSelection(ctx, r, v, f) {
					continue
				}
			}
			if err := c.handoffReservation(ctx, c.db, r, v, f.Observation, nil); err != nil {
				return err
			}
		}
	}
	current := func() bool { return c.writeCurrent(ctx) && c.sameRecords(ctx, c.db) }
	for _, v := range receivers {
		if err := c.handoffReservation(ctx, c.db, c.db[v.Owner.MappingUID], v, f.Observation, current); err != nil {
			return err
		}
	}
	return c.finishGateway(ctx, c.batch.Gateway, c.db)
}

// A freeze blocks writes, not continued demand. Recompute selection after
// withdrawal, when the old device declarations no longer compete.
func (c *cycle) renewalReceivers(f mapping.Facts) map[string]*responsibility {
	receivers := map[string]*responsibility{}
	if !c.snap.Current {
		return receivers
	}
	in := c.input
	in.Old, in.Facts, in.Now = c.db.Prior(c.batch.Name), f, time.Now()
	plans, requests := in.PlanRequests(c.requestFits)
	for _, p := range plans {
		if !p.Selected || p.Reservation != "Cooperative" {
			continue
		}
		r := c.db[p.Owner.MappingUID]
		q := requests[p.Owner.MappingUID]
		if q.App == nil || !started(q.App, r) || r.Gateway != c.batch.Name {
			continue
		}
		v := r.Entries[p.Mapping.MappingID]
		if v == nil || v.Owner != p.Owner || v.Service != target(q.App) || !v.readyForRenewal() {
			continue
		}
		key := endpointName(v.Candidate)
		if prev := receivers[key]; prev == nil || v.Mapping.MappingID < prev.Mapping.MappingID {
			receivers[key] = v
		}
	}
	return receivers
}

// A cleaning peer can itself block selection. Missing checks and temporary
// read failures also cannot prove that a still-covered entry was withdrawn.
// Waiting preserves a reference only, never a previous selection or receipt.
func (c *cycle) awaitSelection(ctx context.Context, r *record, v *responsibility, f mapping.Facts) bool {
	q := c.request(r.AppUID)
	if q.App == nil || !started(q.App, r) || target(q.App) != v.Service ||
		c.snap.Policy != nil && c.snap.Policy.ReservationMode(v.Owner.Class) != "Cooperative" ||
		c.input.Invalid(q, mapping.Prior{Candidate: v.Candidate}) || f.Decisions[v.Mapping.MappingID] == "Deny" {
		return false
	}
	x, err := c.lookupClaim(ctx, v.Candidate)
	return err != nil || x == nil || x.DeletionTimestamp == nil && x.Spec.Intent == "Reserve" && !releasing(x)
}

func (c *cycle) preparePlan(ctx context.Context, a *api.NATMapping, p mapping.Plan, slots int64) error {
	return c.reserveEntry(ctx, c.db, a, p, slots, func() bool { return c.writeCurrent(ctx) && c.sameRecords(ctx, c.db) })
}

func (c *cycle) send(ctx context.Context, cl *gateway.Client, g *api.NATGateway, writes []submission, f mapping.Facts, check func() bool) error {
	before := cl.BeforeSend
	cl.BeforeSend = func(ctx context.Context) bool {
		if !before(ctx) {
			return false
		}
		c.submitted = true
		return true
	}
	defer func() { cl.BeforeSend = before }()
	for len(writes) != 0 {
		err := c.submitSet(ctx, cl, g, c.db, writes, f, check)
		blocked, ok := err.(blockedOwner)
		if !ok {
			return err
		}
		// No prefix left room for its WAL and receipts. Exclude this
		// owner from this pass, including any subsequent preparation.
		for i := range c.input.Requests {
			if string(c.input.Requests[i].App.UID) == blocked.uid {
				c.input.Requests[i].OverLimit = true
				break
			}
		}
		writes = slices.DeleteFunc(writes, func(s submission) bool { return s.entry.Owner.MappingUID == blocked.uid })
	}
	return nil
}

func eligible(r mapping.RequestPlan, v *responsibility, f mapping.Facts, current bool) bool {
	if !current || v.Version == "" && r.OverLimit || v.Op != nil && v.Op.Pending {
		return false
	}
	if r.App == nil || r.App.DeletionTimestamp != nil || r.Reason != "" || v.Cleaning || f.Reason != "" || r.Gateway == nil || r.Gateway.Status.Paused || r.Gateway.Status.ConfirmedBy == "" {
		return false
	}
	id := v.Mapping.MappingID
	if v.Owner.MappingUID != string(r.App.UID) || f.Decisions[id] != "Allow" {
		return false
	}
	// The planner already excluded occupied alternatives. Re-selecting
	// from raw gateway checks here would reintroduce those alternatives.
	p := r.ByID[id]
	return p != nil && p.Selected && p.Owner == v.Owner && p.Revision == f.Revision &&
		(p.Reason == "Existing" || p.Action == mapping.Add) && (v.Version != "" || p.Reservation == v.Reservation)
}
