package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func target(x *api.NATMapping) client.ObjectKey {
	n := string(x.Spec.ServiceRef.Namespace)
	if n == "" {
		n = x.Namespace
	}
	return client.ObjectKey{Namespace: n, Name: string(x.Spec.ServiceRef.Name)}
}
func (e *Engine) resolve(ctx context.Context, x *api.NATMapping, g *api.NATGateway, p *mapping.Policy) mapping.Request {
	r := mapping.Request{App: x, Gateway: g, Policy: p}
	k := target(x)
	if !p.Reference(x.Namespace, k.Namespace) {
		r.Reason = "ReferenceDenied"
		if p == nil {
			r.Reason = "PolicyUnknown"
		}
		return r
	}
	if ok, err := check.Historical(ctx, e.Reader, x, "NATMapping"); err != nil {
		r.Reason = "DependencyUnknown"
		return r
	} else if !ok {
		r.Reason = "InvalidSpec"
		return r
	}
	var svc core.Service
	if err := e.Reader.Get(ctx, k, &svc); err == nil {
		r.Service = &svc
	} else if client.IgnoreNotFound(err) != nil {
		r.Reason = "ServiceUnknown"
		return r
	}
	r.Resolve()
	if p != nil {
		r.OverLimit = r.OverLimit || check.Size(r) > int64(p.Limit)
	}
	return r
}
