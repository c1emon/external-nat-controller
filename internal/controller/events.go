package controller

import (
	"context"
	"log/slog"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Only fixed reasons and notes. Never forward a server response, endpoint,
// condition message or journal field to an Event or the process log.
func (e *Engine) notify(obj client.Object, kind, reason, note string) {
	if e.recorder == nil {
		return
	}
	e.recorder.Eventf(obj, nil, kind, reason, "Reconcile", note)
	log := slog.Info
	if kind == core.EventTypeWarning {
		log = slog.Warn
	}
	log("Resource transition", "reason", reason, "namespace", obj.GetNamespace(), "name", obj.GetName())
}

func (e *Engine) gatewayEvents(g *api.NATGateway, prev api.NATGatewayStatus) {
	if e.recorder == nil {
		return
	}
	s := g.Status
	if s.Paused && !prev.Paused {
		e.notify(g, core.EventTypeWarning, "GatewayPaused", "Verify the current incidents before resuming.")
	} else if !s.Paused && prev.Paused && !s.Retired {
		e.notify(g, core.EventTypeNormal, "GatewayResumed", "The gateway pause has cleared.")
	}
	if s.Isolation != nil && s.Isolation.ConfirmedBy == "" && (prev.Isolation == nil || s.Isolation.ID != prev.Isolation.ID) {
		e.notify(g, core.EventTypeWarning, "IsolationRequired", "Isolate the previous writer and verify outstanding operations.")
	}
	if s.Retired && !prev.Retired {
		e.notify(g, core.EventTypeNormal, "GatewayRetired", "The gateway has been retired.")
	}
	if s.Reason == "UnverifiedRound" && prev.Reason != s.Reason {
		e.notify(g, core.EventTypeWarning, "UnverifiedRound", "Verify the outstanding round before further device requests.")
	}
	old, now := meta.FindStatusCondition(prev.Conditions, "Ready"), meta.FindStatusCondition(s.Conditions, "Ready")
	if now != nil && (old == nil || old.Status != now.Status) {
		if now.Status == "True" {
			e.notify(g, core.EventTypeNormal, "GatewayReady", "The gateway is ready.")
		} else {
			e.notify(g, core.EventTypeWarning, "GatewayNotReady", "Inspect the gateway conditions and access confirmation.")
		}
	}
}

func (e *Engine) mappingEvents(a *api.NATMapping, prev api.NATMappingStatus) {
	if e.recorder == nil {
		return
	}
	s := a.Status
	if len(s.CleanupReviews) > 0 && len(prev.CleanupReviews) == 0 {
		e.notify(a, core.EventTypeWarning, "CleanupReviewRequired", "Verify old entries and outstanding operations before confirming cleanup.")
	}
	if s.Summary == nil || prev.Summary != nil && prev.Summary.State == s.Summary.State {
		return
	}
	switch s.Summary.State {
	case "Degraded", "PartialSuccess", "Failed":
		e.notify(a, core.EventTypeWarning, "MappingImpaired", "Inspect the mapping status and per-entry results.")
	case "Ready":
		e.notify(a, core.EventTypeNormal, "MappingReady", "All current entries are confirmed.")
	}
}

func (e *Engine) publishAction(ctx context.Context, x *api.NATGatewayAction) error {
	if err := e.Client.Status().Update(ctx, x); err != nil {
		return err
	}
	if completed(x.Status) {
		if x.Status.Result == "Succeeded" {
			e.notify(x, core.EventTypeNormal, "ActionSucceeded", "The operation succeeded.")
		} else {
			e.notify(x, core.EventTypeWarning, "ActionIncomplete", "Inspect the final result before retrying failed entries.")
		}
	}
	return nil
}
