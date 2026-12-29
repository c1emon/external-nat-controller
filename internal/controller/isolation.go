package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"slices"
	"time"
)

const roundEvidencePrefix = "external-nat-round-"

// Only an administrator with write access to the controller namespace
// can attest that every request ended and both retry scopes were checked.
func (e *Engine) roundEvidence(ctx context.Context, g *api.NATGateway) (closure, bool) {
	s := g.Status
	c := closure{uid: string(g.UID), connection: s.Connection, id: s.PendingRound, limits: bounds(s), independent: true}
	var x core.ConfigMap
	if e.writer == nil || !bound(g, c) || e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: roundEvidencePrefix + c.id}, &x) != nil || x.Immutable == nil || !*x.Immutable || x.DeletionTimestamp != nil {
		return c, false
	}
	d := x.Data
	if d["gatewayUID"] != c.uid || d["round"] != c.id || d["connection"] != c.connection || d["term"] != s.RoundTerm || d["ended"] != "true" {
		return c, false
	}
	for k, dst := range map[string]*time.Time{"allUntil": &c.limits.All, "writeUntil": &c.limits.Write} {
		if d[k] == "none" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, d[k])
		if err != nil || t.IsZero() {
			return c, false
		}
		if t.After(*dst) {
			*dst = t
		}
	}
	return c, e.writer.check(ctx)
}

func (c *cycle) isolate(ctx context.Context) error {
	g := c.batch.Gateway
	s := &g.Status
	if s.PendingRound == "" || s.RoundTerm == c.writer.term {
		return nil
	}
	var ids []string
	var affected []*record
	for _, r := range c.db {
		if r.GatewayUID != string(g.UID) {
			continue
		}
		for _, v := range r.Entries {
			if op := v.Op; op != nil && op.Round == s.PendingRound {
				if s.RoundTerm != "" && op.Term != s.RoundTerm {
					return errSync
				}
				ids = append(ids, op.ID)
				affected = append(affected, r)
			}
		}
	}
	for _, i := range s.Incidents {
		if i.ActionUID != "" && i.Term == s.RoundTerm && i.Expected != "" {
			ids = append(ids, i.ActionUID)
		}
	}
	if len(ids) == 0 && s.Isolation == nil {
		return nil
	}
	slices.Sort(ids)
	old := s.Isolation
	if old == nil || old.Term != s.RoundTerm || old.Round != s.PendingRound || !slices.Equal(old.Operations, ids) {
		prev := g.DeepCopy().Status
		s.Isolation = &api.Isolation{ID: fresh(), Term: s.RoundTerm, Round: s.PendingRound, Operations: ids}
		return c.save(ctx, g, prev)
	}
	if old.ConfirmedBy != "" || s.PendingAction != "" {
		return nil
	}
	for i := range c.batch.Actions {
		x := &c.batch.Actions[i]
		if completed(x.Status) || x.Spec.Action != "ConfirmIsolation" || string(x.Spec.IncidentID) != old.ID || string(x.Spec.Gateway) != g.Name {
			continue
		}
		valid, err := check.Historical(ctx, c.Reader, x, "NATGatewayAction")
		if err != nil || !valid || !c.sameRecords(ctx, c.db) || !c.writer.check(ctx) {
			return errSync
		}
		uid := string(x.UID)
		for _, r := range affected {
			for _, v := range r.Entries {
				if v.Op != nil && v.Op.Round == old.Round {
					v.Op.IsolatedBy = uid
					v.expireReview()
				}
			}
			if err := c.changedRecord(ctx, r); err != nil {
				return err
			}
		}
		prev := g.DeepCopy().Status
		old.ConfirmedBy = uid
		s.PendingAction = uid
		s.ActionReceipt = "IsolationConfirmed"
		return c.save(ctx, g, prev)
	}
	return nil
}
