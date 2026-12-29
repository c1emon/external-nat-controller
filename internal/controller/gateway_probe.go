package controller

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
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
	var d probeDiagnostic
	return d.probe(ctx, r, requests)
}

func (d *probeDiagnostic) probe(ctx context.Context, r reads, requests []mapping.Request) mapping.Facts {
	*d = probeDiagnostic{stage: "capabilities"}
	f := mapping.Facts{Reason: "GatewayUnknown", Decisions: map[string]string{}}
	failed := func(err error) bool {
		if err == nil {
			return false
		}
		f.Failed = true
		d.recordError(err)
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
		d.failure = "MissingRevision"
		return f
	}
	rev := *cap.Revision
	same := func(h g.Header) bool {
		d.revision = h.Revision
		if h.Revision == nil {
			d.failure = "MissingRevision"
			return false
		}
		if *h.Revision != rev {
			d.failure = "RevisionMismatch"
			return false
		}
		return true
	}
	d.stage = "status"
	status, err := r.Status(ctx)
	if failed(err) {
		return f
	}
	f.Status = status
	if !same(status.Header) {
		f.InvalidatedRead = true
		return f
	}
	d.stage = "observe"
	obs, err := r.Observe(ctx)
	d.observedAt = time.Now()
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
	switch {
	case !gatewayProtectionActive(status.Protection):
		d.stage, d.failure = "status", "Protection"
		f.Reason = "ProtectionUnknown"
		return f
	case !gatewayProtectionActive(obs.Protection):
		d.failure = "Protection"
		f.Reason = "ProtectionUnknown"
		return f
	case !mapping.CompleteCoverage(obs.Coverage):
		d.failure = "Coverage"
		f.Reason = "ProtectionUnknown"
		return f
	}
	affected := map[string]bool{}
	for _, risk := range obs.Risks {
		if risk.Scope == "Gateway" {
			d.failure = "GatewayRisk"
			f.Reason = "ProtectionUnknown"
			return f
		}
		for _, id := range risk.MappingIDs {
			affected[id] = true
		}
	}
	// Health is a separate admission gate. Even a complete observation
	// cannot establish why the device has not reported Ready.
	if status.Health != "Ready" {
		d.stage, d.failure = "status", "Health"
		f.Reason = "GatewayHealthUnknown"
		if status.Health == "Degraded" {
			f.Reason = "GatewayHealthDegraded"
		}
		return f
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
	// Enumerate the read-authorized scope even with no applications. Only
	// static checks require a current, available address from this round.
	d.stage = "interfaces"
	res, err := r.Interfaces(ctx, g.InterfaceRequest{})
	if failed(err) {
		// Even an error response can supersede the observation used for
		// withdrawal. Keep it only for retaining contrary evidence.
		var h *g.HTTPError
		if errors.As(err, &h) && (h.Status == http.StatusConflict || h.Code == "RevisionConflict" ||
			h.Revision != nil && *h.Revision != rev) {
			f.InvalidatedRead = true
			f.Revision = ""
		}
		return f
	}
	if !same(res.Header) {
		f.InvalidatedRead = true
		f.Revision = ""
		return f
	}
	f.Interfaces = make(map[g.Query]g.Snapshot, len(res.Interfaces))
	for _, snapshot := range res.Interfaces {
		f.Interfaces[snapshot.Query] = snapshot
	}
	candidates, known := f.CheckCandidates(candidates)
	if !known {
		d.failure = "InterfaceUnknown"
		return f
	}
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
		d.stage = "check"
		out, err := r.Check(ctx, in)
		partial = partial || err == g.ErrProtocol
		if err != g.ErrProtocol && failed(err) || !same(out.Header) {
			if err == g.ErrProtocol && out.Revision == nil {
				d.recordError(err)
			}
			// Neither a different revision nor an unverifiable response
			// can authorize retirement using the earlier observation.
			f.InvalidatedRead = true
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
		d.stage = "observeRetry"
		o, err := r.Observe(g.WithRetry(ctx))
		d.observedAt = time.Now()
		if err == nil {
			f.Additional = &o
		}
		if failed(err) || !same(o.Header) || !clearView(o) || !gatewayProtectionActive(o.Protection) {
			if d.failure == "" {
				d.failure = "UnclearObservation"
			}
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
