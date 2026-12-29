package controller

import (
	"context"
	"slices"
	"strings"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func writable(g *api.NATGateway, f mapping.Facts, create bool) bool {
	c := f.Capabilities
	if g == nil || !hasNATFinalizer(g) || g.Status.PendingRound == "" || !gateway.ValidVersion(f.Revision) {
		return false
	}
	if !slices.Contains(c.Permissions, "Read") || !slices.Contains(c.Permissions, "Write") || c.Compatibility != "Full" && c.Compatibility != "CleanupOnly" {
		return false
	}
	if !mapping.CompleteCoverage(f.Observation.Coverage) || !f.Observation.Protection.Complete || !f.Status.Protection.Complete || len(f.Observation.Risks) > 0 {
		return false
	}
	if until(g.Status.AllUntil).After(time.Now()) || until(g.Status.WriteUntil).After(time.Now()) {
		return false
	}
	if !create {
		return true
	}
	return c.Compatibility == "Full" && f.Reason == "" && g.Status.ConfirmedBy != "" &&
		!g.Status.Paused && !g.Status.Retiring && !g.Status.Retired && !g.Status.DeviceRetiring &&
		gatewayProtectionActive(f.Status.Protection) && gatewayProtectionActive(f.Observation.Protection)
}

// Only the matching management round may discount its own pending marker.
func (c *cycle) roundPlans() map[string]mapping.RequestPlan {
	in := c.input
	in.Gateway = in.Gateway.DeepCopy()
	in.Gateway.Status.PendingRound = ""
	in.Now = time.Now()
	_, requests := in.PlanRequests(c.requestFits)
	return requests
}

func (v *responsibility) mayDelete(f mapping.Facts) bool {
	// A complete read can authorize another pure Delete at the same
	// revision. Both attempts are fenced by that revision.
	prior := v.Op
	if v.deleteDelayed() || f.Observation.Revision == nil || *f.Observation.Revision != f.Revision ||
		v.Base == "" || gateway.Compare(f.Revision, v.Base) < 0 ||
		!v.currentVersion(f.Revision) ||
		prior != nil && (prior.Kind == "Delete" || prior.Kind == "Restore") && gateway.Compare(f.Revision, prior.Expected) < 0 {
		return false
	}
	for _, d := range f.Observation.Mappings {
		if d.Mapping.MappingID == v.Mapping.MappingID && (v.needsFence() || mapping.Inspect(v.intent(), f.Observation, nil).Accepted != mapping.Yes) {
			return false
		}
	}
	return true
}

func (e *Engine) maySubmit(ctx context.Context, db inventory, s submission, r *record, f mapping.Facts) bool {
	v := s.entry
	if s.kind() == "Delete" {
		return v.mayDelete(f)
	}
	if s.app == nil || s.slots < int64(len(r.Entries)) || !started(s.app, r) || !f.Capabilities.Supports(v.Mapping) ||
		(s.kind() == "Restore" && (!v.restorable(f) || v.Op.RetryAfter.After(time.Now()))) ||
		v.Op != nil && v.Op.Pending && !v.sameRestore(f) {
		return false
	}
	// A lost Restore can be retried only against the exact stopped version.
	// Siblings in that same lost request remain fenced by the same revision.
	if _, ok := db.shareForWrite(v, f); !ok || !e.claimReady(ctx, db) || !e.canUseReservation(ctx, v) {
		return false
	}
	for _, rec := range db {
		for _, old := range rec.Entries {
			if old.Owner.GatewayUID != v.Owner.GatewayUID {
				continue
			}
			if old.risky() || old != v && old.Op != nil && old.Op.Pending && !sameRestoreRound(old, v, f) {
				return false
			}
		}
	}
	return true
}

// Never pull a later ID from this application past an earlier eligible ID
// of another owner. Quotas are resolved on the device in mappingId order.
func (e *Engine) selectGroup(ctx context.Context, g *api.NATGateway, db inventory, writes []submission, f mapping.Facts) (applyGroup, error) {
	slices.SortFunc(writes, func(a, b submission) int {
		return strings.Compare(a.entry.Mapping.MappingID, b.entry.Mapping.MappingID)
	})
	var batch applyGroup
	for _, s := range writes {
		v := s.entry
		r := db[v.Owner.MappingUID]
		if batch.record != nil && (r != batch.record || s.kind() != batch.kind || s.app != batch.app || s.slots != batch.slots) {
			break
		}
		if uint64(len(batch.entries)) >= f.Capabilities.Limits.MaxBatch || len(batch.entries) >= (1<<20)/resultReserve {
			break
		}
		if !writable(g, f, s.kind() != "Delete") || r == nil || r.Entries[v.Mapping.MappingID] != v ||
			r.GatewayUID != string(g.UID) || r.Connection != connection(g.Spec) || v.Withdrawn {
			continue
		}
		if !e.maySubmit(ctx, db, s, r, f) {
			continue
		}
		if !batch.add(s, r, f) {
			// A single oversized item must not starve smaller, independent items.
			var single applyGroup
			if batch.record != nil && single.add(s, r, f) {
				break
			}
			if s.kind() != "Delete" && v.Rejection != "RequestTooLarge" {
				v.Rejection = "RequestTooLarge"
				if err := e.persist(ctx, r); err != nil {
					return batch, err
				}
			}
		}
	}
	return batch, nil
}

// Only a proven local non-dispatch allows selection of a different owner
// against the same observation. Never turn an API/CAS error into a skip.
type blockedOwner struct{ uid string }

func (blockedOwner) Error() string { return errCapacity.Error() }

func (e *Engine) submitSet(ctx context.Context, cl *gateway.Client, g *api.NATGateway, db inventory, writes []submission, f mapping.Facts, current func() bool) error {
	if len(writes) == 0 || !current() {
		return nil
	}
	batch, err := e.selectGroup(ctx, g, db, writes, f)
	if err != nil || len(batch.entries) == 0 {
		return err
	}
	r := batch.record
	rollback, err := batch.stage(e.writer.term, g.Status.PendingRound, f)
	if err == errCapacity {
		return blockedOwner{r.AppUID}
	}
	if err != nil {
		return err
	}
	if err := e.persist(ctx, r); err != nil {
		return err
	}
	valid := func() bool {
		// A read or journal update can outlast the admission check that
		// started this cycle. Only a pure Delete can proceed independently.
		if batch.kind != "Delete" && !e.admissionAllowed(ctx) {
			return false
		}
		var live api.NATGateway
		if e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live) != nil ||
			live.UID != g.UID || live.ResourceVersion != g.ResourceVersion || live.Status.PendingRound != g.Status.PendingRound ||
			!writable(&live, f, batch.kind != "Delete") || !e.sameRecords(ctx, db) || batch.capacity() != nil {
			return false
		}
		if batch.kind != "Delete" {
			if !e.claimReady(ctx, db) {
				return false
			}
			for _, v := range batch.entries {
				if !e.canUseReservation(ctx, v) {
					return false
				}
			}
		}
		return current() && e.writer.check(ctx)
	}
	if !valid() {
		rollback()
		return e.persist(ctx, r)
	}
	out, err := cl.Apply(ctx, batch.request)
	e.metrics.applied(out, err)
	if !e.writer.check(ctx) {
		return errSync
	}
	if h, ok := err.(*gateway.HTTPError); err == gateway.ErrBlocked || ok && h.Status == 409 && h.Code == "RevisionConflict" {
		rollback()
		return e.persist(ctx, r)
	}
	done := batch.receipts(out, err, time.Now().UTC())
	// Evidence is durable for every member before *any* Pending is cleared.
	// Any crash between these writes is handled by ordinary per-ID recovery.
	if err := e.persist(ctx, r); err != nil || len(done) == 0 {
		return err
	}
	for _, op := range done {
		op.Pending = false
	}
	return e.persist(ctx, r)
}
