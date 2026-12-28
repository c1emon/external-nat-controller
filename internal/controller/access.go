package controller

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
	v1 "k8s.io/api/admission/v1"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func unique(ctx context.Context, r client.Reader, g *api.NATGateway) bool {
	ok, err := endpointAvailable(ctx, r, g)
	return err == nil && ok
}

func endpointAvailable(ctx context.Context, r client.Reader, g *api.NATGateway) (bool, error) {
	var list api.NATGatewayList
	if err := r.List(ctx, &list); err != nil {
		return false, err
	}
	for _, other := range list.Items {
		if other.Name != g.Name && Endpoint(g.Spec) == Endpoint(other.Spec) {
			return false, nil
		}
	}
	return true, nil
}

func locked(s api.NATGatewayStatus) bool {
	now := time.Now()
	return s.ClaimDrainBlocked || len(s.UnsafeEndpoints) > 0 || s.PendingAction != "" || s.PendingRound != "" || s.Paused || s.Retiring || s.DeviceRetiring && !s.Retired || s.AllUntil != nil && s.AllUntil.Time.After(now) || s.WriteUntil != nil && s.WriteUntil.Time.After(now)
}

func groups(s api.NATGatewaySpec) map[api.GroupName]api.ExternalIPGroup {
	out := map[api.GroupName]api.ExternalIPGroup{}
	for _, g := range s.ExternalIPGroups {
		if g.Mode == "" {
			g.Mode = "Static"
		}
		if g.Interface == "" {
			g.Interface = s.Interface
		}
		out[g.Name] = g
	}
	return out
}

func (e *Engine) protectAdmission(ctx context.Context, r admission.Request) bool {
	if r.Kind.Kind == "NATGatewayAction" {
		var x api.NATGatewayAction
		return json.Unmarshal(r.OldObject.Raw, &x) == nil && completed(x.Status)
	}
	var old, n api.NATGateway
	del := r.Operation == v1.Delete
	if !del && json.Unmarshal(r.Object.Raw, &n) != nil {
		return false
	}
	if r.Operation == v1.Create {
		return unique(ctx, e.Reader, &n)
	}
	if json.Unmarshal(r.OldObject.Raw, &old) != nil {
		return false
	}
	move := del || connection(n.Spec) != connection(old.Spec)
	if !del && Endpoint(old.Spec) != Endpoint(n.Spec) && !unique(ctx, e.Reader, &n) {
		return false
	}
	s := old.Status
	if !del && (move && s.Retired || frozenChange(old, n.Spec)) {
		return false
	}
	if move && (locked(s) || !del && (s.Connection != connection(old.Spec) || s.GatewayUID != string(old.UID))) {
		return false
	}
	before, after := groups(old.Spec), groups(n.Spec)
	for _, id := range s.ExternalIPGroups {
		if before[id.Name].Name == "" && after[id.Name].Name != "" {
			return false
		}
	}
	changed := map[api.GroupName]bool{}
	for k, g := range before {
		v := after[k]
		if v.Mode != g.Mode || v.Family != g.Family || v.Interface != g.Interface {
			changed[k] = true
		}
	}
	if !move && len(changed) == 0 {
		return true
	}
	if e.writer != nil {
		db, err := e.recover(ctx)
		if err != nil {
			return false
		}
		for _, r := range db {
			if r.Gateway == old.Name && len(r.Entries) > 0 {
				return false
			}
		}
	}
	if e.Risk != nil && e.Risk(old.Name) {
		return false
	}
	var acts api.NATGatewayActionList
	if e.Reader.List(ctx, &acts) != nil {
		return false
	}
	for _, x := range acts.Items {
		if string(x.Spec.Gateway) == old.Name && !completed(x.Status) {
			return false
		}
	}
	return e.noReferences(ctx, old, move, changed)
}

func (e *Engine) noReferences(ctx context.Context, old api.NATGateway, move bool, changed map[api.GroupName]bool) bool {
	var list api.NATMappingList
	if e.Reader.List(ctx, &list) != nil {
		return false
	}
	p := e.Read(ctx).Policy
	for _, x := range list.Items {
		if string(x.Spec.Gateway) != old.Name {
			continue
		}
		if len(old.Spec.Policies) == 0 || p != nil && !p.Reference(x.Namespace, string(x.Spec.ServiceRef.Namespace)) {
			continue
		}
		if ok, err := check.Historical(ctx, e.Reader, &x, "NATMapping"); !ok || err != nil {
			return false
		}
		if !p.Reference(x.Namespace, string(x.Spec.ServiceRef.Namespace)) {
			if p == nil {
				return false
			}
			continue
		}
		var svc core.Service
		err := e.Reader.Get(ctx, target(&x), &svc)
		if client.IgnoreNotFound(err) != nil {
			return false
		}
		if err == nil {
			x.Spec.Mappings = possibleGroups(x, old, svc, p)
		}
		if references(x, old.Spec, p, move, changed) {
			return false
		}
	}
	return true
}

func references(x api.NATMapping, s api.NATGatewaySpec, p *mapping.Policy, move bool, changed map[api.GroupName]bool) bool {
	for _, g := range x.Spec.Mappings {
		var a = mapping.Access{Namespace: x.Namespace, Mode: "DNAT"}
		if len(g.Protocols) == 1 {
			a.Protocol = string(g.Protocols[0])
		}
		if g.ServicePorts != nil {
			if n, v, _ := mapping.Ports(g.ServicePorts.String()); n == 1 {
				a.Service = v
			}
		}
		if g.ExternalPorts == nil {
			a.External = a.Service
		} else if n, v, _ := mapping.Ports(g.ExternalPorts.String()); n == 1 {
			a.External = v
		}
		families := g.Families
		if len(families) == 0 && len(g.IPs) == 0 && p != nil {
			families = p.Families
		}
		if len(g.IPs) > 0 {
			for _, v := range g.IPs {
				a.VIP, _ = netip.ParseAddr(string(v))
				if a.VIP.Is4() {
					families = append(families, "IPv4")
				} else {
					families = append(families, "IPv6")
				}
			}
			if len(g.IPs) > 1 {
				a.VIP = netip.Addr{}
			}
		}
		if len(families) == 0 {
			families = []api.Family{"IPv4", "IPv6"}
		}
		for _, f := range families {
			if f == "IPv6" {
				if move {
					a.Mode = "Firewall"
					if a.Match(s.Policies) != mapping.Excluded {
						return true
					}
					a.Mode = "DNAT"
				}
				if !move && mapping.EntryMode(s, a.VIP) != "DNAT" {
					continue
				}
			}
			group := mapping.Group(s, g, f)
			a.Group = string(group.Name)
			if (move || changed[group.Name]) && (move || group.Name != "") && a.Match(s.Policies) != mapping.Excluded {
				return true
			}
		}
	}
	return false
}

func frozenChange(old api.NATGateway, next api.NATGatewaySpec) bool {
	frozen := old.Status.Frozen
	if len(frozen) == 0 {
		return false
	}
	all := slices.Contains(frozen, "*")
	blocked := func(group api.GroupName) bool {
		if all || slices.Contains(frozen, string(group)) {
			return true
		}
		return false
	}
	for _, family := range []api.Family{"IPv4", "IPv6"} {
		a := mapping.Group(old.Spec, api.MappingGroup{}, family)
		b := mapping.Group(next, api.MappingGroup{}, family)
		if b.Name != "" && a.Name != b.Name && blocked(b.Name) {
			return true
		}
	}
	if next.IPv6 == nil || old.Spec.IPv6 == nil {
		return false
	}
	for _, rule := range next.IPv6.Rules {
		denied := all || rule.Mode == "Firewall" && slices.Contains(frozen, "Firewall") || rule.Mode == "DNAT" && blocked(mapping.Group(next, api.MappingGroup{}, "IPv6").Name)
		if !denied {
			continue
		}
		for _, prior := range old.Spec.IPv6.Rules {
			if prior.Mode == rule.Mode {
				continue
			}
			for _, from := range prior.CIDRs {
				a, _ := netip.ParsePrefix(string(from))
				for _, to := range rule.CIDRs {
					b, _ := netip.ParsePrefix(string(to))
					if a.Overlaps(b) {
						return true
					}
				}
			}
		}
	}
	return false
}
