package controller

import (
	"context"
	"encoding/json/v2"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"slices"
	"time"
)

func (e *Engine) sameRecords(ctx context.Context, db inventory) bool {
	fresh, err := e.recover(ctx)
	if err != nil || len(fresh) != len(db) {
		return false
	}
	for uid, r := range db {
		f := fresh[uid]
		if f == nil || f.secret.UID != r.secret.UID || f.secret.ResourceVersion != r.secret.ResourceVersion {
			return false
		}
	}
	return true
}
func writable(g *api.NATGateway, f mapping.Facts, create bool) bool {
	c := f.Capabilities
	if g == nil || !protectedObject(g) || g.Status.PendingRound == "" || !gateway.ValidVersion(f.Revision) || !slices.Contains(c.Permissions, "Read") || !slices.Contains(c.Permissions, "Write") || c.Compatibility != "Full" && c.Compatibility != "CleanupOnly" || !mapping.CompleteCoverage(f.Observation.Coverage) || !f.Observation.Protection.Complete || !f.Status.Protection.Complete || len(f.Observation.Risks) > 0 || until(g.Status.AllUntil).After(time.Now()) || until(g.Status.WriteUntil).After(time.Now()) {
		return false
	}
	if !create {
		return true
	}
	return c.Compatibility == "Full" && f.Reason == "" && g.Status.ConfirmedBy != "" && !g.Status.Paused && !g.Status.Retiring && !g.Status.Retired && !g.Status.DeviceRetiring && protected(f.Status.Protection) && protected(f.Observation.Protection)
}

// Only the matching management round may discount its own pending marker.
func roundPlans(in mapping.Input) []mapping.Plan {
	in.Gateway = in.Gateway.DeepCopy()
	in.Gateway.Status.PendingRound = ""
	in.Now = time.Now()
	return in.Plans()
}
func (v *responsibility) needsFence() bool {
	return v.Version == "" && v.Op != nil && v.Op.Pending &&
		(v.Op.Kind == "Create" || v.Op.Kind == "Delete" && v.CreateOp != nil && v.CreateOp.Pending)
}

func (v *responsibility) deleteDelayed() bool {
	return v.Op != nil && v.Op.Kind == "Delete" && v.Op.RetryAfter.After(time.Now())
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
	previous, base := v.Op, v.Base
	original := v.CreateOp
	if create {
		if _, ok := db.share(v.Candidate); !ok || !started(a, r) || v.Version != "" || previous != nil && previous.Pending || !e.protected(ctx, v) || !fits(a, r, 0) {
			return nil
		}
		for _, rec := range db {
			for _, old := range rec.Entries {
				if old.Op != nil && old.Op.Pending || old.risky() {
					return nil
				}
			}
		}
		op.Kind = "Create"
		req.Upsert = append(req.Upsert, gateway.Upsert{Intent: "Create", Mapping: v.Mapping})
	} else {
		// A fresh complete read can authorize a new pure Delete at the
		// same revision. Both attempts are fenced by the same revision.
		if v.deleteDelayed() || f.Observation.Revision == nil || *f.Observation.Revision != f.Revision || v.Base == "" || gateway.Compare(f.Revision, v.Base) < 0 || v.Version != "" && gateway.Compare(f.Revision, v.Version) < 0 || previous != nil && previous.Kind == "Delete" && gateway.Compare(f.Revision, previous.Expected) < 0 {
			return nil
		}
		for _, d := range f.Observation.Mappings {
			if d.Mapping.MappingID == id && (fence || mapping.Inspect(v.prior().Intent, f.Observation, nil).Accepted != mapping.Yes) {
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
	if create {
		v.Base = f.Revision
	} else if previous != nil && previous.Kind == "Create" {
		v.CreateOp = previous
	}
	v.Op = op
	if !recordFits(r, resultReserve) {
		v.Op, v.CreateOp, v.Base = previous, original, base
		return errSync
	}
	if err := e.persist(ctx, r); err != nil {
		return err
	}
	valid := func() bool {
		var live api.NATGateway
		if e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live) != nil || live.UID != g.UID || live.ResourceVersion != g.ResourceVersion || live.Status.PendingRound != op.Round || !writable(&live, f, create) || !e.sameRecords(ctx, db) {
			return false
		}
		if create && (!e.protected(ctx, v) || !fits(a, r, 0)) {
			return false
		}
		return current() && e.writer.check(ctx)
	}
	if !valid() {
		v.Op = previous
		v.CreateOp = original
		v.Base = base
		return e.persist(ctx, r)
	}
	out, err := cl.Apply(ctx, req)
	if !e.writer.check(ctx) {
		return errSync
	}
	if h, ok := err.(*gateway.HTTPError); err == gateway.ErrBlocked || ok && h.Status == 409 && h.Code == "RevisionConflict" {
		v.Op = previous
		v.CreateOp = original
		v.Base = base
		return e.persist(ctx, r)
	}
	if !create {
		op.RetryAfter = time.Now().UTC().Add(time.Second)
	}
	v.mergeRisks(out.Risks)
	if out.Revision != nil {
		if len(*out.Revision) > maxSavedVersion {
			v.RiskUnknown = true
			return e.persist(ctx, r)
		}
		op.Revision = *out.Revision
	}
	if len(out.Results) != 1 || out.Results[0].MappingID != id {
		return e.persist(ctx, r)
	}
	result := out.Results[0]
	if result.MappingVersion != nil && len(*result.MappingVersion) > maxSavedVersion {
		v.RiskUnknown = true
		return e.persist(ctx, r)
	}
	op.Outcome = result.Outcome
	op.Effects = result.Effects
	resolved := false
	if err == nil {
		switch result.Outcome {
		case "Accepted":
			v.Version = *result.MappingVersion
			v.RetryAfter = time.Time{}
			v.Rejection = ""
			resolved = true
		case "Rejected", "Failed":
			if create && result.MappingVersion == nil && len(out.Risks) == 0 && len(result.Effects) == 0 {
				resolved = true
				v.Base = ""
			}
		case "Deleted":
			op.RetryAfter = time.Time{}
			resolved = true
		}
	}
	if resolved && v.Base == "" {
		v.RetryAfter = time.Now().UTC().Add(30 * time.Second)
		v.Rejection = result.Outcome
		v.Op = nil
		return e.persist(ctx, r)
	}
	if err = e.persist(ctx, r); err != nil || !resolved {
		return err
	}
	op.Pending = false
	return e.persist(ctx, r)
}
