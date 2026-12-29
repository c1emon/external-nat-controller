package controller

import (
	"context"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func captureIncidents(g *api.NATGateway, f mapping.Facts) {
	s := &g.Status
	if s.Retired {
		return
	}
	protections := []gateway.Protection{f.Status.Protection, f.Observation.Protection}
	if f.Additional != nil {
		protections = append(protections, f.Additional.Protection)
	}
	for _, p := range protections {
		// Retirement is permanent for this gateway identity. Capture it
		// before discarding mismatched reads or submitting a cleanup.
		if reportsRetirement(p) {
			s.DeviceRetiring = true
		}
		for _, event := range p.Incidents {
			s.Paused = true
			if slices.ContainsFunc(s.Incidents, func(x api.PauseIncident) bool { return x.EventID == event.EventID }) {
				continue
			}
			reason := "DeviceViolation"
			if event.Reason == "PortViolation" || event.Reason == "IsolationViolation" {
				reason = event.Reason
			}
			s.Incidents = append(s.Incidents, api.PauseIncident{ID: fresh(), EventID: event.EventID, Reason: reason, Evidence: eventEvidence(event, f)})
		}
	}
	captureViolations(s, f)
	// An older controller persisted only the pause bit. Keep the local
	// restriction until an administrator verifies a complete device view.
	if s.Paused && len(s.Incidents) == 0 {
		s.Incidents = []api.PauseIncident{{ID: fresh(), Reason: "VerificationRequired"}}
	}
}

func (e *Engine) requestResume(ctx context.Context, g *api.NATGateway, x *api.NATGatewayAction) error {
	id := string(x.UID)
	if g != nil && g.DeletionTimestamp == nil && g.Status.GatewayUID == string(g.UID) && g.Status.Paused && !g.Status.Retired && !g.Status.Retiring {
		for i := range g.Status.Incidents {
			item := &g.Status.Incidents[i]
			if item.ID != string(x.Spec.IncidentID) || item.ActionUID != "" && item.ActionUID != id {
				continue
			}
			if g.Status.DeviceRetiring && (item.ActionUID == "" || item.Expected == "" && item.Term == "") {
				if item.ActionUID != "" {
					prev := g.DeepCopy().Status
					item.ActionUID = ""
					if err := e.save(ctx, g, prev); err != nil {
						return err
					}
				}
				return e.reject(ctx, x, "ResumeRejected")
			}
			prev := g.DeepCopy().Status
			item.ActionUID = id
			if err := e.save(ctx, g, prev); err != nil {
				return err
			}
			return e.running(ctx, x, "PendingVerification")
		}
	}
	return e.reject(ctx, x, "StaleIncident")
}
func (e *Engine) running(ctx context.Context, x *api.NATGatewayAction, reason string) error {
	if x.Status.Phase == "Running" && x.Status.Reason == reason {
		return nil
	}
	if x.Status.StartedAt == nil {
		now := meta.Now()
		x.Status.StartedAt = &now
	}
	x.Status.ObservedGeneration = x.Generation
	x.Status.Phase = "Running"
	x.Status.Reason = reason
	return e.publishAction(ctx, x)
}
func (e *Engine) reject(ctx context.Context, x *api.NATGatewayAction, reason string) error {
	now := meta.Now()
	if x.Status.StartedAt == nil {
		x.Status.StartedAt = &now
	}
	x.Status.ObservedGeneration = x.Generation
	x.Status.Phase = "Completed"
	x.Status.Result = "Failed"
	x.Status.Reason = reason
	x.Status.FinishedAt = &now
	return e.publishAction(ctx, x)
}

func hasEvent(p gateway.Protection, id string) bool {
	return slices.ContainsFunc(p.Incidents, func(x gateway.Incident) bool { return x.EventID == id })
}

func (c *cycle) resume(ctx context.Context, cl *gateway.Client, f mapping.Facts) error {
	g := c.batch.Gateway
	s := &g.Status
	if s.PendingAction != "" || s.Retiring || s.Retired || !clearView(f.Observation) || !f.Status.Protection.Complete || !gateway.ValidVersion(f.Revision) {
		return nil
	}
	for i, item := range s.Incidents {
		if item.ActionUID == "" {
			continue
		}
		if !slices.ContainsFunc(c.batch.Actions, func(x api.NATGatewayAction) bool {
			return string(x.UID) == item.ActionUID && string(x.Spec.IncidentID) == item.ID && x.Spec.Action == "Resume" && !completed(x.Status)
		}) {
			continue
		}
		present := hasEvent(f.Observation.Protection, item.EventID)
		if present != hasEvent(f.Status.Protection, item.EventID) {
			continue
		}
		if s.DeviceRetiring || reportsRetirement(f.Status.Protection) || reportsRetirement(f.Observation.Protection) {
			// Retirement can start after registration. Never unpause or
			// resend. A recorded CAS still needs a newer paired read to
			// exclude a delayed request before releasing its action UID.
			if (item.Expected != "" || item.Term != "") && (!pairedRetirementRead(f) ||
				!gateway.ValidVersion(item.Expected) || gateway.Compare(f.Revision, item.Expected) <= 0) {
				continue
			}
			return c.resumeReceipt(ctx, i, false)
		}
		if !present {
			if item.Expected != "" && gateway.Compare(f.Revision, item.Expected) <= 0 {
				continue
			}
			// Clearing a local pause can enable additions even without a
			// device request. Recheck after the paired observation.
			if !c.admissionAllowed(ctx) || !c.writeCurrent(ctx) {
				return errSync
			}
			return c.resumeReceipt(ctx, i, true)
		}
		if !writable(g, f, false) || f.Capabilities.Compatibility != "Full" || s.ConfirmedBy == "" || *f.Status.Protection.EmergencyDisabled || *f.Observation.Protection.EmergencyDisabled {
			return nil
		}
		// A fresh paired read still shows the same event. Only one CAS can resolve it.
		if item.Expected != "" && gateway.Compare(f.Revision, item.Expected) < 0 {
			continue
		}
		prev := g.DeepCopy().Status
		s.Incidents[i].Expected = f.Revision
		s.Incidents[i].Term = c.writer.term
		if err := c.save(ctx, g, prev); err != nil {
			return err
		}
		if !c.admissionAllowed(ctx) || !c.writeCurrent(ctx) || !c.sameRecords(ctx, c.db) {
			return errSync
		}
		c.submitted = true
		out, err := cl.Resume(ctx, gateway.ResumeRequest{EventID: item.EventID, ExpectedRevision: f.Revision})
		if c.metrics != nil && (err != nil || out.Outcome != "Resolved") {
			c.metrics.submitFailures.Inc()
		}
		if !c.writer.check(ctx) {
			return errSync
		}
		if err == nil && reportsRetirement(out.Protection) {
			prev := g.DeepCopy().Status
			captureIncidents(g, mapping.Facts{Status: gateway.Status{Protection: out.Protection}})
			if err := c.save(ctx, g, prev); err != nil {
				return err
			}
		}
		if err == nil && out.Outcome == "Rejected" {
			return c.resumeReceipt(ctx, i, false)
		}
		// Even a positive receipt needs a new paired status and observe.
		return nil
	}
	return nil
}

func (c *cycle) resumeReceipt(ctx context.Context, index int, success bool) error {
	g := c.batch.Gateway
	prev := g.DeepCopy().Status
	s := &g.Status
	s.PendingAction = s.Incidents[index].ActionUID
	if success {
		for _, key := range s.Incidents[index].Evidence {
			if !slices.Contains(s.Acknowledged, key) {
				s.Acknowledged = append(s.Acknowledged, key)
			}
		}
		s.Incidents = slices.Delete(s.Incidents, index, index+1)
		s.Paused = len(s.Incidents) != 0
		s.ActionReceipt = "Resumed"
	} else {
		s.Incidents[index].ActionUID = ""
		s.Incidents[index].Expected = ""
		s.Incidents[index].Term = ""
		s.ActionReceipt = "ResumeRejected"
	}
	c.requeueWithin(time.Second)
	return c.save(ctx, g, prev)
}
