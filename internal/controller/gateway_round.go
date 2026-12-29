package controller

import (
	"context"
	"log/slog"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Only a completed local round or independently verified evidence can
// enter finish. A persisted marker alone cannot establish the deadlines.
type closure struct {
	independent         bool
	observed            *mapping.Facts
	generation          int64
	uid, connection, id string
	limits              gateway.Backoff
}

func until(v *meta.MicroTime) time.Time {
	if v == nil {
		return time.Time{}
	}
	return v.Time
}
func later(v *meta.MicroTime, t time.Time) *meta.MicroTime {
	if !t.After(until(v)) {
		return v
	}
	// Kubernetes stores microseconds. Never round a restriction down.
	x := meta.NewMicroTime(t.Add(time.Microsecond - 1).Truncate(time.Microsecond))
	return &x
}
func bounds(s api.NATGatewayStatus) gateway.Backoff {
	return gateway.Backoff{All: until(s.AllUntil), Write: until(s.WriteUntil)}
}
func bound(g *api.NATGateway, c closure) bool {
	return c.uid != "" && c.uid == string(g.UID) && g.Status.GatewayUID == c.uid && c.connection == connection(g.Spec) && c.connection == g.Status.Connection && c.id != ""
}

// Only a verified, unapplied write may retain its API rejection class.
func roundRejected(err error) bool {
	return apierrors.IsConflict(err) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err)
}

func (e *Engine) begin(ctx context.Context, g *api.NATGateway) (closure, error) {
	// A reconcile may have entered before shutdown but still be preparing
	// its first device request. Only drain rounds already admitted.
	if e.writer != nil && !e.writer.accepting() {
		return closure{}, errSync
	}
	c := closure{uid: string(g.UID), generation: g.Generation, connection: connection(g.Spec), id: fresh(), limits: bounds(g.Status)}
	if e.writer != nil && !hasNATFinalizer(g) || !bound(g, c) || g.DeletionTimestamp != nil || g.Status.PendingRound != "" || c.limits.All.After(time.Now()) {
		return c, errSync
	}
	obj := g.DeepCopy()
	obj.Status.PendingRound = c.id
	if e.writer != nil {
		obj.Status.RoundTerm = e.writer.term
	}
	// A timeout can mean either outcome. Always check the exact token live.
	writeErr := e.Client.Status().Update(ctx, obj)
	var live api.NATGateway
	if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live); err != nil {
		return c, errSync
	}
	if e.writer != nil && !hasNATFinalizer(&live) || !bound(&live, c) || live.Generation != c.generation || live.DeletionTimestamp != nil || until(live.Status.AllUntil).After(time.Now()) {
		return c, errSync
	}
	if live.Status.PendingRound == "" && roundRejected(writeErr) {
		return closure{}, writeErr
	}
	if live.Status.PendingRound != c.id || e.writer != nil && live.Status.RoundTerm != e.writer.term {
		return c, errSync
	}
	*g = live
	return c, nil
}
func (e *Engine) finish(ctx context.Context, g *api.NATGateway, c closure) error {
	var writeErr error
	for attempt := 0; ; attempt++ {
		var live api.NATGateway
		if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live); err != nil {
			return errSync
		}
		if !bound(&live, c) {
			return errSync
		}
		s := &live.Status
		if s.PendingRound == "" && !until(s.AllUntil).Before(c.limits.All) && !until(s.WriteUntil).Before(c.limits.Write) {
			*g = live
			e.closing.Delete(c.id)
			return nil
		}
		if s.PendingRound != c.id || s.Isolation != nil && s.Isolation.ConfirmedBy == "" || e.writer != nil && (!c.independent && s.RoundTerm != e.writer.term || !e.writer.check(ctx)) {
			return errSync
		}
		// Check the last attempt too. A lost reply can hide a committed
		// closure, or the token may now belong to a different round.
		if attempt == 3 {
			if live.Generation == g.Generation && roundRejected(writeErr) {
				return writeErr
			}
			return errSync
		}
		prev := live.DeepCopy().Status
		if c.independent {
			// The previous process may have lost a negative observation before
			// persisting it. Recheck the device before any endpoint is reused.
			s.UnsafeEndpoints = []string{"*"}
		}
		if c.observed != nil {
			retainGatewayRestrictions(&live, *c.observed, c.generation)
		}
		s.AllUntil = later(s.AllUntil, c.limits.All)
		s.WriteUntil = later(s.WriteUntil, c.limits.Write)
		s.PendingRound = ""
		s.RoundTerm = ""
		s.Isolation = nil
		writeErr = e.Client.Status().Update(ctx, &live)
		if writeErr == nil {
			e.gatewayEvents(&live, prev)
			*g = live
			e.closing.Delete(c.id)
			return nil
		}
	}
}

type onRound func(*gateway.Client, mapping.Facts) error

func (e *Engine) managed(ctx context.Context, g *api.NATGateway, requests []mapping.Request, refs *authVersions, run onRound) (mapping.Facts, error) {
	return e.manage(ctx, g, requests, refs, run, (*probeDiagnostic).probe)
}

type readRound func(*probeDiagnostic, context.Context, reads, []mapping.Request) mapping.Facts

func (e *Engine) manage(ctx context.Context, g *api.NATGateway, requests []mapping.Request, refs *authVersions, run onRound, read readRound) (mapping.Facts, error) {
	gen := g.Generation
	s := g.Status
	if s.PendingRound != "" {
		if s.Isolation != nil && s.Isolation.ConfirmedBy == "" {
			return mapping.Facts{Reason: "IsolationRequired"}, nil
		}
		if v, ok := e.closing.Load(s.PendingRound); ok {
			if err := e.finish(ctx, g, v.(closure)); err != nil {
				return mapping.Facts{}, err
			}
			s = g.Status
		} else if evidence, ok := e.roundEvidence(ctx, g); ok {
			if err := e.finish(ctx, g, evidence); err != nil {
				return mapping.Facts{}, err
			}
			s = g.Status
		} else {
			return mapping.Facts{Reason: "UnverifiedRound"}, nil
		}
		if g.Generation != gen {
			return mapping.Facts{}, errSync
		}
	}
	if until(s.AllUntil).After(time.Now()) {
		return mapping.Facts{Reason: "Backoff"}, nil
	}
	cl, err := e.connect(ctx, g.Spec, refs)
	if err != nil {
		return mapping.Facts{Reason: "ConnectionInvalid"}, nil
	}
	defer cl.Close()
	if e.writer != nil {
		cl.BeforeSend = e.writer.check
	}
	c, err := e.begin(ctx, g)
	if err != nil {
		if c.id != "" && g.Status.PendingRound == "" {
			e.closing.Store(c.id, c)
			_ = e.finish(ctx, g, c)
		}
		return mapping.Facts{}, err
	}
	cl.Restrict(bounds(g.Status))
	var d probeDiagnostic
	facts := read(&d, ctx, cl, requests)
	// A restored pre-retirement backup may present an internally consistent
	// active view. Never use it to clear prior risk, hand off or send writes.
	statusRetiring := reportsRetirement(facts.Status.Protection)
	observeRetiring := reportsRetirement(facts.Observation.Protection)
	if facts.Revision != "" && (statusRetiring != observeRetiring || g.Status.DeviceRetiring && !statusRetiring) {
		facts.InvalidatedRead = true
		facts.Revision = ""
		facts.Decisions = nil
		facts.Reason = "ProtectionUnknown"
		d.stage, d.failure = "observe", "RetirementMismatch"
	}
	e.metrics.probe(facts)
	e.reportProbe(slog.Default(), g, d, facts)
	var runErr error
	if run != nil {
		runErr = run(cl, facts)
	}
	if runErr != nil || run == nil {
		c.observed = &facts
	}
	c.limits = cl.Backoff()
	if facts.Failed {
		floor := time.Now().Add(time.Second)
		deadline := &c.limits.All
		if facts.WriteRetry {
			deadline = &c.limits.Write
		}
		if deadline.Before(floor) {
			*deadline = floor
		}
	}
	e.closing.Store(c.id, c)
	if err = e.finish(ctx, g, c); err != nil {
		return mapping.Facts{}, err
	}
	if g.Generation != gen {
		return mapping.Facts{}, errSync
	}
	return facts, runErr
}
