package controller

import (
	"context"
	"encoding/json/v2"
	"slices"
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
func roundPlans(in mapping.Input) []mapping.Plan {
	in.Gateway = in.Gateway.DeepCopy()
	in.Gateway.Status.PendingRound = ""
	in.Now = time.Now()
	return in.Plans()
}

func (e *Engine) submit(ctx context.Context, cl *gateway.Client, g *api.NATGateway, db inventory, a *api.NATMapping, v *responsibility, f mapping.Facts, current func() bool) error {
	fence := v.needsFence()
	create := !v.Cleaning && !fence
	id := v.Mapping.MappingID
	r := db[v.Owner.MappingUID]
	if !writable(g, f, create) || r == nil || r.Entries[id] != v || r.GatewayUID != string(g.UID) || r.Connection != connection(g.Spec) || v.Withdrawn || !current() {
		return nil
	}
	req := gateway.ApplyRequest{ExpectedRevision: f.Revision, Upsert: []gateway.Upsert{}, Delete: []string{}}
	op := &operation{ID: fresh(), Term: e.writer.term, Round: g.Status.PendingRound, Expected: f.Revision, Pending: true}
	previous := v.Op
	if create {
		if !f.Capabilities.Supports(v.Mapping) {
			return nil
		}
		restore := v.Version != ""
		if restore && (!v.restorable(f) || previous.RetryAfter.After(time.Now())) {
			return nil
		}
		if _, ok := db.share(v.Candidate); !ok || !e.claimReady(ctx, db) || !started(a, r) || previous != nil && previous.Pending && !v.sameRestore(f) || !e.canUseReservation(ctx, v) || !fits(a, r, 0) {
			return nil
		}
		for _, rec := range db {
			for _, old := range rec.Entries {
				if old.Owner.GatewayUID == v.Owner.GatewayUID && (old != v && old.Op != nil && old.Op.Pending || old.risky()) {
					return nil
				}
			}
		}
		op.Kind = "Create"
		if restore {
			op.Kind = "Restore"
			if v.sameRestore(f) {
				op.ID = previous.ID
				op.Rechecked = true
			}
		}
		req.Upsert = append(req.Upsert, gateway.Upsert{Intent: op.Kind, Mapping: v.Mapping})
	} else {
		// A fresh complete read can authorize a new pure Delete at the
		// same revision. Both attempts are fenced by the same revision.
		if v.deleteDelayed() || f.Observation.Revision == nil || *f.Observation.Revision != f.Revision ||
			v.Base == "" || gateway.Compare(f.Revision, v.Base) < 0 ||
			v.Version != "" && gateway.Compare(f.Revision, v.Version) < 0 ||
			previous != nil && (previous.Kind == "Delete" || previous.Kind == "Restore") && gateway.Compare(f.Revision, previous.Expected) < 0 {
			return nil
		}
		for _, d := range f.Observation.Mappings {
			if d.Mapping.MappingID == id && (fence || mapping.Inspect(v.intent(), f.Observation, nil).Accepted != mapping.Yes) {
				return nil
			}
		}
		op.Kind = "Delete"
		req.Delete = append(req.Delete, id)
	}
	data, err := json.Marshal(req)
	if err != nil || !req.Valid() || uint64(len(data)) > f.Capabilities.Limits.MaxRequestBytes {
		if create && v.Rejection != "RequestTooLarge" {
			v.Rejection = "RequestTooLarge"
			return e.persist(ctx, r)
		}
		return nil
	}
	review := v.Review
	v.Review = nil
	undo := v.register(op)
	rollback := func() { undo(); v.Review = review }
	if !recordFits(r, resultReserve) {
		rollback()
		return errSync
	}
	if err := e.persist(ctx, r); err != nil {
		return err
	}
	valid := func() bool {
		var live api.NATGateway
		if e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live) != nil ||
			live.UID != g.UID || live.ResourceVersion != g.ResourceVersion ||
			live.Status.PendingRound != op.Round || !writable(&live, f, create) || !e.sameRecords(ctx, db) {
			return false
		}
		if create && (!e.claimReady(ctx, db) || !e.canUseReservation(ctx, v) || !fits(a, r, 0)) {
			return false
		}
		return current() && e.writer.check(ctx)
	}
	if !valid() {
		rollback()
		return e.persist(ctx, r)
	}
	out, err := cl.Apply(ctx, req)
	if !e.writer.check(ctx) {
		return errSync
	}
	if h, ok := err.(*gateway.HTTPError); err == gateway.ErrBlocked || ok && h.Status == 409 && h.Code == "RevisionConflict" {
		rollback()
		return e.persist(ctx, r)
	}
	finish := v.recordReceipt(out, err, time.Now().UTC())
	// Persist evidence before clearing the pending marker. A restart
	// between these writes must still reconcile the original operation.
	if err := e.persist(ctx, r); err != nil || !finish {
		return err
	}
	op.Pending = false
	return e.persist(ctx, r)
}
