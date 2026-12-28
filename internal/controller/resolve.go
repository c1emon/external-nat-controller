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

// Only fully resolved exclusions remove protection. A missing dependency
// retains the old scope even if another independent group is denied.
func possibleGroups(x api.NATMapping, g api.NATGateway, s core.Service, p *mapping.Policy) []api.MappingGroup {
	if mapping.Count(x.Spec, p) > mapping.MaxChoices {
		return x.Spec.Mappings
	}
	var out []api.MappingGroup
	for _, v := range x.Spec.Mappings {
		test := func(part api.MappingGroup) {
			copy := x
			copy.Spec.Mappings = []api.MappingGroup{part}
			r := mapping.Request{App: &copy, Gateway: &g, Service: &s, Policy: p}
			r.Resolve()
			possible := len(r.Choices) == 0
			for _, c := range r.Choices {
				if c.Reason == "Denied" || c.Reason == "PortCountMismatch" {
					continue
				}
				possible = true
				// All authorized alternatives within a family use the
				// same DNAT group. One known VIP proves that reference.
				if len(part.IPs) == 0 && len(c.Options) != 0 && c.Options[0].Mapping.Family == "IPv6" {
					part.Families = nil
					part.IPs = []api.Name{api.Name(c.Options[0].Mapping.TargetAddress)}
					break
				}
			}
			if possible {
				out = append(out, part)
			}
		}
		if len(v.IPs) != 0 {
			for _, ip := range v.IPs {
				part := v
				part.IPs = []api.Name{ip}
				test(part)
			}
			continue
		}
		families := v.Families
		if len(families) == 0 && p != nil {
			families = p.Families
		}
		if len(families) == 0 {
			test(v)
		}
		for _, f := range families {
			part := v
			part.Families = []api.Family{f}
			test(part)
		}
	}
	return out
}
