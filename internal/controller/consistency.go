package controller

import (
	"context"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Indexed lists drive scheduling. Recheck the whole competing set directly
// before publication so a newly arrived request cannot be silently omitted.
func (e *Engine) dependenciesCurrent(ctx context.Context, b Batch, in mapping.Input, s Snapshot, usable bool) bool {
	latest := e.Read(ctx)
	if latest.Version != s.Version || latest.Source != s.Source || latest.Current != s.Current {
		return false
	}
	var g api.NATGateway
	err := e.Reader.Get(ctx, client.ObjectKey{Name: b.Name}, &g)
	if b.Gateway == nil {
		if err == nil || client.IgnoreNotFound(err) != nil {
			return false
		}
	} else if err != nil || g.UID != b.Gateway.UID || g.ResourceVersion != b.Gateway.ResourceVersion || usable && !unique(ctx, e.Reader, &g) {
		return false
	}
	var list api.NATMappingList
	if e.Reader.List(ctx, &list) != nil {
		return false
	}
	versions := map[string]string{}
	for _, x := range list.Items {
		if string(x.Spec.Gateway) == b.Name {
			versions[string(x.UID)] = x.ResourceVersion
		}
	}
	if len(versions) != len(in.Requests) {
		return false
	}
	for _, r := range in.Requests {
		if versions[string(r.App.UID)] != r.App.ResourceVersion {
			return false
		}
		if r.Service != nil || r.Reason == "WaitingService" {
			var live core.Service
			err := e.Reader.Get(ctx, target(r.App), &live)
			if r.Service == nil {
				if err == nil || client.IgnoreNotFound(err) != nil {
					return false
				}
			} else if err != nil || live.UID != r.Service.UID || live.ResourceVersion != r.Service.ResourceVersion {
				return false
			}
		}
	}
	return true
}

func (c *cycle) writeCurrent(ctx context.Context) bool {
	return c.writer.check(ctx) && c.dependenciesCurrent(ctx, c.batch, c.input, c.snap, true) && c.refs.current(ctx, c.Engine, c.batch.Gateway)
}
