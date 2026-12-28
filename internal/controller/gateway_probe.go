package controller

import (
	"context"
	"encoding/json/v2"
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"slices"
	"strings"
)

type reads interface {
	Capabilities(context.Context) (g.Capabilities, error)
	Status(context.Context) (g.Status, error)
	Interfaces(context.Context, g.InterfaceRequest) (g.Interfaces, error)
	Observe(context.Context) (g.Observation, error)
	Check(context.Context, g.CheckRequest) (g.Checks, error)
}

func gatewayProtectionActive(p g.Protection) bool {
	return p.Complete && p.EmergencyDisabled != nil && !*p.EmergencyDisabled && p.Retiring != nil && !*p.Retiring && len(p.Incidents) == 0
}
func probe(ctx context.Context, r reads, requests []mapping.Request) mapping.Facts {
	f := mapping.Facts{Reason: "GatewayUnknown", Decisions: map[string]string{}, Available: map[string]bool{}}
	failed := func(err error) bool {
		if err == nil {
			return false
		}
		f.Failed = true
		if http, ok := err.(*g.HTTPError); ok {
			f.WriteRetry = !http.Retry.Write.IsZero()
		}
		return true
	}
	cap, err := r.Capabilities(ctx)
	if failed(err) {
		return f
	}
	f.Capabilities = cap
	if cap.Compatibility == "Unsupported" {
		f.Reason = "Unsupported"
		return f
	}
	if !slices.Contains(cap.Permissions, "Read") {
		f.Reason = "PermissionDenied"
		return f
	}
	if cap.Revision == nil {
		return f
	}
	rev := *cap.Revision
	same := func(h g.Header) bool { return h.Revision != nil && *h.Revision == rev }
	status, err := r.Status(ctx)
	if failed(err) {
		return f
	}
	f.Status = status
	if !same(status.Header) {
		f.InvalidatedRead = true
		return f
	}
	obs, err := r.Observe(ctx)
	if failed(err) {
		return f
	}
	if !same(obs.Header) {
		// A valid observation may advance independently of status. Only
		// correlated negative evidence is usable across revisions.
		f.Additional = &obs
		f.InvalidatedRead = true
		return f
	}
	f.Observation = obs
	f.Revision = rev
	if !gatewayProtectionActive(status.Protection) || !gatewayProtectionActive(obs.Protection) || !mapping.CompleteCoverage(obs.Coverage) || status.Health != "Ready" {
		f.Reason = "ProtectionUnknown"
		return f
	}
	affected := map[string]bool{}
	for _, risk := range obs.Risks {
		if risk.Scope == "Gateway" {
			f.Reason = "ProtectionUnknown"
			return f
		}
		for _, id := range risk.MappingIDs {
			affected[id] = true
		}
	}
	var candidates []g.Mapping
	seen := map[string]bool{}
	for _, x := range requests {
		for _, c := range x.Choices {
			for _, v := range c.Options {
				m := v.Mapping
				if !seen[m.MappingID] && !affected[m.MappingID] && cap.Supports(m) {
					seen[m.MappingID] = true
					candidates = append(candidates, m)
				}
			}
		}
	}
	// Each filtered request is valid even for a gateway with maxBatch=1.
	// A complete Unknown snapshot affects only its own interface and family.
	query := func(m g.Mapping) g.Query { return g.Query{Family: m.Family, Interface: m.Interface} }
	available := map[g.Query]map[string]bool{}
	known := false
	for _, candidate := range candidates {
		q := query(candidate)
		if _, ok := available[q]; ok {
			continue
		}
		available[q] = map[string]bool{}
		res, err := r.Interfaces(ctx, g.InterfaceRequest{Queries: []g.Query{q}})
		if failed(err) || len(res.Interfaces) != 1 || res.Interfaces[0].Query != q {
			return f
		}
		if !same(res.Header) {
			f.InvalidatedRead = true
			return f
		}
		if res.Interfaces[0].State == "Unknown" {
			continue
		}
		known = true
		for _, v := range res.Interfaces[0].Addresses {
			if v.State == "Available" {
				ip := g.ParseAddress(v.Address).String()
				available[q][ip] = true
				f.Available[ip] = true
			}
		}
	}
	if len(candidates) > 0 && !known {
		return f
	}
	candidates = slices.DeleteFunc(candidates, func(m g.Mapping) bool { return !available[query(m)][m.ExternalAddress] })
	slices.SortFunc(candidates, func(a, b g.Mapping) int { return strings.Compare(a.MappingID, b.MappingID) })
	partial := false
	for len(candidates) > 0 {
		in := g.CheckRequest{ExpectedRevision: rev}
		base, _ := json.Marshal(in)
		size := uint64(len(base))
		for _, m := range candidates {
			data, _ := json.Marshal(m)
			next := size + uint64(len(data))
			if len(in.Candidates) > 0 {
				next++
			}
			if next > cap.Limits.MaxRequestBytes || uint64(len(in.Candidates)) >= cap.Limits.MaxBatch {
				break
			}
			size = next
			in.Candidates = append(in.Candidates, m)
		}
		if len(in.Candidates) == 0 {
			f.Reason = "RequestTooLarge"
			return f
		}
		out, err := r.Check(ctx, in)
		partial = partial || err == g.ErrProtocol
		if err != g.ErrProtocol && failed(err) || !same(out.Header) {
			f.Decisions = nil
			f.Revision = ""
			return f
		}
		for _, v := range out.Results {
			f.Decisions[v.MappingID] = v.Decision
		}
		candidates = candidates[len(in.Candidates):]
	}
	if partial {
		o, err := r.Observe(ctx)
		if err == nil {
			f.Additional = &o
		}
		if failed(err) || !same(o.Header) || !clearView(o) || !gatewayProtectionActive(o.Protection) {
			// Both reads may contain negative evidence. Neither can authorize
			// a withdrawal, handoff or positive status in this round.
			f.InvalidatedRead = true
			f.Revision = ""
			return f
		}
		first := f.Observation
		f.Additional = &first
		f.Observation = o
	}
	f.Reason = ""
	if cap.Compatibility != "Full" {
		f.Reason = "CleanupOnly"
	} else if !slices.Contains(cap.Permissions, "Write") {
		f.Reason = "PermissionDenied"
	}
	return f
}
