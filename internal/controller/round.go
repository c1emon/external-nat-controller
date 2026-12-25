package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"time"
)

// Only a completed local round or independently verified evidence can
// enter finish. A persisted marker alone cannot establish the deadlines.
type closure struct {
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
func (e *Engine) begin(ctx context.Context, g *api.NATGateway) (closure, error) {
	c := closure{string(g.UID), connection(g.Spec), fresh(), bounds(g.Status)}
	if e.writer != nil && !protectedObject(g) || !bound(g, c) || g.DeletionTimestamp != nil || g.Status.PendingRound != "" || c.limits.All.After(time.Now()) {
		return c, errSync
	}
	obj := g.DeepCopy()
	obj.Status.PendingRound = c.id
	// A timeout can mean either outcome. Always check the exact token live.
	_ = e.Client.Status().Update(ctx, obj)
	var live api.NATGateway
	if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live); err != nil {
		return c, err
	}
	if e.writer != nil && !protectedObject(&live) || !bound(&live, c) || live.Status.PendingRound != c.id || live.Generation != g.Generation || live.DeletionTimestamp != nil || until(live.Status.AllUntil).After(time.Now()) {
		return c, errSync
	}
	*g = live
	return c, nil
}
func (e *Engine) finish(ctx context.Context, g *api.NATGateway, c closure) error {
	for range 3 {
		var live api.NATGateway
		if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live); err != nil {
			return err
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
		if s.PendingRound != c.id {
			return errSync
		}
		s.AllUntil = later(s.AllUntil, c.limits.All)
		s.WriteUntil = later(s.WriteUntil, c.limits.Write)
		s.PendingRound = ""
		if err := e.Client.Status().Update(ctx, &live); err == nil {
			*g = live
			e.closing.Delete(c.id)
			return nil
		}
	}
	return errSync
}
func (e *Engine) poll(ctx context.Context, g *api.NATGateway, requests []mapping.Request) (mapping.Facts, error) {
	return e.readRound(ctx, g, requests, &authVersions{})
}
func (e *Engine) readRound(ctx context.Context, g *api.NATGateway, requests []mapping.Request, refs *authVersions) (mapping.Facts, error) {
	return e.managed(ctx, g, requests, refs, nil)
}

type onRound func(*gateway.Client, mapping.Facts) error

func (e *Engine) managed(ctx context.Context, g *api.NATGateway, requests []mapping.Request, refs *authVersions, run onRound) (mapping.Facts, error) {
	s := g.Status
	if s.PendingRound != "" {
		if v, ok := e.closing.Load(s.PendingRound); ok {
			if err := e.finish(ctx, g, v.(closure)); err != nil {
				return mapping.Facts{}, err
			}
			s = g.Status
		} else {
			return mapping.Facts{Reason: "UnverifiedRound"}, nil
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
	gen := g.Generation
	facts := probe(ctx, cl, requests)
	var runErr error
	if run != nil {
		runErr = run(cl, facts)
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
