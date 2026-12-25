package mapping

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"net/netip"
	"slices"
	"time"
)

type Prior struct {
	Pending bool
	Candidate
	Intent   Intent
	Evidence Evidence
	Cleaning bool
}
type Input struct {
	Gateway       *api.NATGateway
	PolicyVersion string
	Current       bool
	Requests      []Request
	Old           []Prior
	Facts         Facts
	Now           time.Time
}
type Plan struct {
	Candidate
	Index                                                           int
	Generation                                                      int64
	GatewayUID, Connection, PolicyVersion, Revision, ServiceVersion string
	Action, Reason                                                  string
	Evidence                                                        Evidence
	Depends                                                         []string
}

const (
	Keep    = "Keep"
	Add     = "Add"
	Wait    = "Wait"
	Cleanup = "Cleanup"
)

func collision(a, b gateway.Mapping) bool {
	return a.Protocol == b.Protocol && (a.ExternalAddress == b.ExternalAddress && a.ExternalPort == b.ExternalPort || a.TargetAddress == b.TargetAddress && a.TargetPort == b.TargetPort)
}
func sameTarget(a, b gateway.Mapping) bool {
	return a.TargetAddress == b.TargetAddress && a.TargetPort == b.TargetPort && a.Protocol == b.Protocol
}
func (in Input) base(r Request) Plan {
	p := Plan{Index: -1, PolicyVersion: in.PolicyVersion, Revision: in.Facts.Revision, Action: Wait}
	if r.App != nil {
		p.Generation = r.App.Generation
		p.Owner.MappingUID = string(r.App.UID)
	}
	if r.Service != nil {
		p.ServiceVersion = r.Service.ResourceVersion
	}
	if g := in.Gateway; g != nil {
		p.GatewayUID = string(g.UID)
		p.Connection = g.Status.Connection
	}
	return p
}

// Invalidate only on independent local evidence. A denied check, empty
// observation, ambiguity or a stopped device entry never revokes ownership.
func (in Input) invalid(r Request, old Prior) string {
	if old.Cleaning {
		return "Cleaning"
	}
	if r.App == nil || r.App.DeletionTimestamp != nil {
		return "Withdrawn"
	}
	if r.Reason == "ReferenceDenied" || r.Reason == "WaitingService" || r.Reason == "NotLoadBalancer" {
		return r.Reason
	}
	m := old.Mapping
	g := in.Gateway
	if g != nil {
		group := ""
		for _, id := range g.Status.ExternalIPGroups {
			if id.GroupID == old.Owner.GroupID {
				group = string(id.Name)
			}
		}
		if group == "" {
			for _, declared := range g.Spec.ExternalIPGroups {
				if declared.Name == old.Group || old.Group == "" {
					return ""
				}
			}
			return "GroupRemoved"
		}
		vip, _ := netip.ParseAddr(m.TargetAddress)
		a := Access{r.App.Namespace, m.Protocol, m.Mode, group, vip, m.ExternalPort, m.TargetPort}
		if a.Match(g.Spec.Policies) != Allowed {
			return "Revoked"
		}
		for _, v := range g.Spec.ExternalIPGroups {
			if string(v.Name) == group && v.Mode != "Dynamic" && !slices.Contains(v.Addresses, api.Name(m.ExternalAddress)) {
				return "MemberRemoved"
			}
		}
	}
	if svc := r.Service; svc != nil {
		class := ""
		if svc.Spec.LoadBalancerClass != nil {
			class = *svc.Spec.LoadBalancerClass
		}
		if string(svc.UID) != old.Owner.ServiceUID || class != old.Owner.Class {
			return "ServiceChanged"
		}
		found := false
		for _, ip := range svc.Status.LoadBalancer.Ingress {
			if ip.IP == m.TargetAddress {
				found = true
			}
		}
		if !found {
			return "TargetRemoved"
		}
	}
	if r.Reason != "" || len(r.Choices) == 0 {
		return ""
	}
	uncertain := false
	for _, c := range r.Choices {
		for _, v := range c.Options {
			if v.Mapping.MappingID == m.MappingID {
				return ""
			}
		}
		switch c.Reason {
		case "", "PortCountMismatch", "Denied":
		default:
			uncertain = uncertain || couldCover(r, c.Index, old)
		}
	}
	if uncertain {
		return ""
	}
	return "Replaced"
}
func (in Input) gate(r Request, c Candidate) string {
	g := in.Gateway
	if r.App.DeletionTimestamp != nil {
		return "Withdrawn"
	}
	if r.OverLimit {
		return "CapacityExceeded"
	}
	if !in.Current {
		return "PolicyPending"
	}
	if g == nil || g.DeletionTimestamp != nil {
		return "WaitingGateway"
	}
	s := g.Status
	if s.Paused || s.DeviceRetiring || s.Retired || s.Retiring || s.PendingRound != "" {
		return "GatewayBlocked"
	}
	if s.ConfirmedBy == "" || s.GatewayUID != string(g.UID) {
		return "Unconfirmed"
	}
	if s.WriteUntil != nil && s.WriteUntil.Time.After(in.Now) || s.AllUntil != nil && s.AllUntil.Time.After(in.Now) {
		return "Backoff"
	}
	if in.Facts.Reason != "" {
		return in.Facts.Reason
	}
	if in.Facts.Revision == "" {
		return "Unknown"
	}
	if slices.Contains(s.Frozen, "*") || slices.Contains(s.Frozen, string(c.Group)) || slices.Contains(s.Frozen, c.Owner.GroupID) {
		return "Frozen"
	}
	return ""
}
func (in Input) Plans() []Plan {
	apps := map[string]Request{}
	for _, r := range in.Requests {
		apps[string(r.App.UID)] = r
	}
	old := map[string]bool{}
	var out []Plan
	cleaning := map[string]bool{}
	var held []Candidate
	for _, v := range in.Old {
		r := apps[v.Owner.MappingUID]
		p := in.base(r)
		p.Candidate = v.Candidate
		p.Evidence = v.Evidence
		id := v.Mapping.MappingID
		mismatch := canonical(v.Intent.Mapping) != canonical(v.Mapping)
		for _, d := range in.Facts.Observation.Mappings {
			if d.Mapping.MappingID == id && (canonical(d.Mapping) != canonical(v.Mapping) || d.BaseRevision != v.Intent.BaseRevision || v.Intent.MappingVersion != "" && v.Intent.MappingVersion != d.MappingVersion) {
				mismatch = true
			}
		}
		if mismatch || id == "" || in.Gateway == nil || v.Owner.GatewayUID != p.GatewayUID || v.Intent.Mapping.MappingID != id {
			p.Reason = "OwnershipUnknown"
			out = append(out, p)
			held = append(held, v.Candidate)
			continue
		}
		old[id] = true
		held = append(held, v.Candidate)
		if reason := in.invalid(r, v); reason != "" {
			p.Action = Cleanup
			p.Reason = reason
			cleaning[id] = true
		} else {
			if v.Pending {
				p.Action = Wait
				p.Reason = "OperationUnknown"
				out = append(out, p)
				continue
			}
			p.Action = Keep
			p.Reason = "Verify"
			if in.Facts.Revision != "" && in.Facts.Observation.Coverage.Declarations {
				limited := in.Facts.Observation
				limited.Coverage.Runtime = false
				p.Evidence = Inspect(v.Intent, limited, &v.Evidence)
				for _, ch := range r.Choices {
					c, why := ch.Select(in.Facts.Decisions)
					if why == "" && c.Mapping.MappingID == id {
						p.Evidence = Inspect(v.Intent, in.Facts.Observation, &v.Evidence)
						break
					}
				}
			}
		}
		out = append(out, p)
	}
	for _, d := range in.Facts.Observation.Mappings {
		if !old[d.Mapping.MappingID] {
			held = append(held, Candidate{Mapping: d.Mapping})
		}
	}
	var contend []int
	var unknown []Candidate
	counts := map[string]int{}
	for _, r := range in.Requests {
		if r.Reason != "" {
			p := in.base(r)
			p.Reason = r.Reason
			out = append(out, p)
			continue
		}
		for _, choice := range r.Choices {
			p := in.base(r)
			p.Index = choice.Index
			decisions := map[string]string{}
			for _, o := range choice.Options {
				id := o.Mapping.MappingID
				decisions[id] = in.Facts.Decisions[id]
				if decisions[id] != "Deny" && in.uncertainConflict(o) {
					decisions[id] = "Unknown"
				}
				for _, h := range held {
					if h.Mapping.MappingID == id && !old[id] {
						decisions[id] = "Unknown"
						continue
					}
					if h.Owner.MappingUID != o.Owner.MappingUID && collision(h.Mapping, o.Mapping) {
						decisions[id] = "Deny"
						p.Depends = append(p.Depends, h.Mapping.MappingID)
					}
				}
			}
			c, why := choice.Select(decisions)
			// An unavailable gateway cannot select a new target. Retain the
			// identity of a unique, locally authorized existing result for
			// publication only. Leave c empty and the action at Wait.
			if why == "Unknown" && len(choice.Options) == 1 && old[choice.Options[0].Mapping.MappingID] {
				p.Candidate = choice.Options[0]
			}
			if why == "Denied" && len(p.Depends) > 0 {
				why = "Conflict"
			}
			if why == "Unknown" && in.gate(r, choice.Options[0]) == "" {
				for _, o := range choice.Options {
					if decisions[o.Mapping.MappingID] != "Deny" {
						unknown = append(unknown, o)
					}
				}
			}
			if c.Mapping.MappingID != "" {
				p.Candidate = c
				id := c.Mapping.MappingID
				counts[id]++
				if old[id] {
					if counts[id] > 1 {
						why = "Duplicate"
					} else {
						why = "Existing"
					}
				}
				if why == "" {
					why = in.gate(r, c)
				}
				if why == "" {
					for _, h := range held {
						if cleaning[h.Mapping.MappingID] && h.Owner.MappingUID == c.Owner.MappingUID && (collision(h.Mapping, c.Mapping) || h.Mapping.ExternalPort == c.Mapping.ExternalPort && h.Mapping.TargetPort == c.Mapping.TargetPort) {
							why = "CleanupPending"
							p.Depends = append(p.Depends, h.Mapping.MappingID)
						}
					}
				}
				if why == "" {
					for _, h := range held {
						if h.Mapping.MappingID == id || collision(h.Mapping, c.Mapping) {
							why = "Conflict"
							p.Depends = append(p.Depends, h.Mapping.MappingID)
						}
					}
				}
				if why == "" {
					contend = append(contend, len(out))
				}
			}
			p.Reason = why
			out = append(out, p)
		}
	}
	// Compare against the full set. No winner is assigned by iteration order.
	for _, i := range contend {
		p := &out[i]
		if counts[p.Mapping.MappingID] > 1 {
			p.Reason = "Duplicate"
			continue
		}
		for _, v := range unknown {
			if collision(p.Mapping, v.Mapping) {
				p.Reason = "Unknown"
				break
			}
		}
		for _, j := range contend {
			q := out[j]
			if i == j || counts[q.Mapping.MappingID] > 1 || !collision(p.Mapping, q.Mapping) {
				continue
			}
			p.Reason = "Conflict"
			if shareSupported(p.Candidate, q.Candidate, in.Facts.Capabilities) {
				p.Reason = "UnsupportedFeature"
				continue
			}
			break
		}
		if p.Reason == "" {
			p.Action = Add
			p.Reason = "PendingProtection"
		}
	}
	return out
}
func Public(r Request, plans []Plan) api.NATMappingStatus {
	s := api.NATMappingStatus{ObservedGeneration: r.App.Generation, Reason: r.Reason}
	if r.Reason != "" {
		return s
	}
	for _, p := range plans {
		if p.Owner.MappingUID == string(r.App.UID) && p.Index >= 0 {
			s.Decisions = append(s.Decisions, api.Decision{Index: int32(p.Index), Reason: p.Reason})
		}
	}
	return s
}

func couldCover(r Request, index int, old Prior) bool {
	g := r.App.Spec.Mappings[index]
	m := old.Mapping
	if len(g.Protocols) > 0 && !slices.Contains(g.Protocols, api.Protocol(m.Protocol)) {
		return false
	}
	if len(g.IPs) > 0 && !slices.Contains(g.IPs, api.Name(m.TargetAddress)) {
		return false
	}
	families := g.Families
	if len(families) == 0 && len(g.IPs) == 0 && r.Policy != nil {
		families = r.Policy.Families
	}
	if len(families) > 0 && !slices.Contains(families, "IPv4") {
		return false
	}
	if g.ServicePorts != nil {
		if n, v, _ := Ports(g.ServicePorts.String()); n == 1 && v != m.TargetPort {
			return false
		}
	}
	if g.ExternalPorts != nil {
		if n, v, _ := Ports(g.ExternalPorts.String()); n == 1 && v != m.ExternalPort {
			return false
		}
	} else if m.ExternalPort != m.TargetPort {
		return false
	}
	if r.Gateway != nil && old.Group != "" {
		group := Group(r.Gateway.Spec, g, "IPv4")
		if group.Name != "" && group.Name != old.Group {
			return false
		}
	}
	return true
}
func shareSupported(a, b Candidate, c gateway.Capabilities) bool {
	x, y := a.Mapping, b.Mapping
	if !sameTarget(x, y) || a.Owner.ServiceUID != b.Owner.ServiceUID {
		return false
	}
	kind := "Combined"
	if x.ExternalAddress == y.ExternalAddress {
		if x.ExternalPort == y.ExternalPort {
			return false
		}
		kind = "Ports"
	} else if x.ExternalPort == y.ExternalPort {
		kind = "Addresses"
	}
	for _, p := range c.Profiles {
		if p.Family == "IPv4" && p.Protocol == "TCP" && p.Mode == "DNAT" && p.AddressType == "Static" && slices.Contains(p.MultipleExternalEntries, kind) {
			return true
		}
	}
	return false
}

// Missing fields are wildcards when bounding an unverified deviation.
func deviationConflict(d gateway.Deviation, m gateway.Mapping) bool {
	if d.Withdrawal == "Verified" || d.Protocol != nil && *d.Protocol != m.Protocol {
		return false
	}
	return (d.Address == nil || *d.Address == m.ExternalAddress) && (d.ExternalPort == nil || *d.ExternalPort == m.ExternalPort) ||
		(d.TargetAddress == nil || *d.TargetAddress == m.TargetAddress) && (d.TargetPort == nil || *d.TargetPort == m.TargetPort)
}
func (in Input) uncertainConflict(v Candidate) bool {
	m := v.Mapping
	for _, d := range in.Facts.Observation.Mappings {
		for _, dev := range d.Deviations {
			if deviationConflict(dev, m) {
				return true
			}
		}
	}
	for _, risk := range in.Facts.Observation.Risks {
		if risk.Scope == "Gateway" || slices.Contains(risk.MappingIDs, m.MappingID) {
			return true
		}
		for _, dev := range risk.Deviations {
			if deviationConflict(dev, m) {
				return true
			}
		}
		if len(risk.Deviations) == 0 {
			for _, id := range risk.MappingIDs {
				if !slices.ContainsFunc(in.Facts.Observation.Mappings, func(d gateway.Declaration) bool { return d.Mapping.MappingID == id }) {
					return true
				}
			}
		}
	}
	for _, r := range in.Requests {
		if r.Reason != "ServiceUnknown" && r.Reason != "DependencyUnknown" {
			continue
		}
		if r.App.DeletionTimestamp != nil {
			continue
		}
		if r.Reason == "DependencyUnknown" {
			return true
		}
		for _, g := range r.App.Spec.Mappings {
			if len(g.Protocols) > 0 && !slices.Contains(g.Protocols, "TCP") {
				continue
			}
			if len(g.Families) > 0 && !slices.Contains(g.Families, "IPv4") {
				continue
			}
			group := Group(in.Gateway.Spec, g, "IPv4")
			if group.Name == "" {
				continue
			}
			a := Access{Namespace: r.App.Namespace, Protocol: "TCP", Mode: "DNAT", Group: string(group.Name)}
			if g.ServicePorts != nil {
				if n, p, _ := Ports(g.ServicePorts.String()); n == 1 {
					a.Service = p
				}
			}
			if g.ExternalPorts == nil {
				a.External = a.Service
			} else if n, p, _ := Ports(g.ExternalPorts.String()); n == 1 {
				a.External = p
			}
			if a.Match(in.Gateway.Spec.Policies) == Excluded {
				continue
			}
			if (a.Service == 0 || a.Service == m.TargetPort) && (len(g.IPs) == 0 || slices.Contains(g.IPs, api.Name(m.TargetAddress))) {
				return true
			}
			if (a.External == 0 || a.External == m.ExternalPort) && slices.Contains(group.Addresses, api.Name(m.ExternalAddress)) {
				return true
			}
		}
	}
	return false
}

// Invalid also applies to protected candidates without device priority.
func (in Input) Invalid(r Request, v Prior) bool { return in.invalid(r, v) != "" }
