package controller

import (
	"context"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func completed(s api.NATGatewayActionStatus) bool {
	return s.Phase == "Completed" && s.FinishedAt != nil && (s.Result == "Failed" || s.Result == "Succeeded" || s.Result == "PartialSuccess")
}

// Persist the target transition before acknowledging the action. PendingAction
// prevents a second transition from destroying evidence of a lost reply.
func (e *Engine) actions(ctx context.Context, g *api.NATGateway, actions []api.NATGatewayAction, usable bool) error {
	if err := e.clearMissingAction(ctx, g); err != nil {
		return err
	}
	for i := range actions {
		x := &actions[i]
		if err := e.action(ctx, g, x, usable); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) clearMissingAction(ctx context.Context, g *api.NATGateway) error {
	if g == nil || g.Status.PendingAction == "" || g.Status.PendingAction != g.Status.ConfirmedBy && g.Status.ActionReceipt == "" {
		return nil
	}
	var live api.NATGatewayActionList
	if err := e.Reader.List(ctx, &live); err != nil {
		return err
	}
	for _, a := range live.Items {
		if string(a.UID) == g.Status.PendingAction {
			return nil
		}
	}
	// A completed action may have been deleted before the final status write.
	prev := g.Status
	g.Status.PendingAction = ""
	g.Status.ActionReceipt = ""
	return e.save(ctx, g, prev)
}

func (e *Engine) action(ctx context.Context, g *api.NATGateway, x *api.NATGatewayAction, usable bool) error {
	id := string(x.UID)
	s := &x.Status
	adopted := g != nil && g.Status.ConfirmedBy == id && x.Spec.Action == "ConfirmCapabilities"
	receipt := ""
	if g != nil && g.Status.PendingAction == id {
		receipt = g.Status.ActionReceipt
	}
	if g != nil && g.Status.PendingAction == id && !adopted && receipt == "" {
		if s.Phase != "Running" && !completed(*s) {
			s.Phase = "Running"
			s.Reason = "PendingVerification"
			if err := e.Client.Status().Update(ctx, x); err != nil {
				return err
			}
		}
		return nil
	}
	if !completed(*s) {
		valid, err := check.Historical(ctx, e.Reader, x, "NATGatewayAction")
		if err != nil {
			return err
		}
		if valid && receipt == "" && x.Spec.Action == "Retire" {
			return e.requestRetirement(ctx, g, x)
		}
		if valid && x.Spec.Action == "ConfirmMappingCleanup" && g != nil && e.writer != nil {
			return e.running(ctx, x, "CheckingCleanup")
		}
		if valid && receipt == "" && x.Spec.Action == "ConfirmIsolation" {
			return e.reject(ctx, x, "StaleIsolation")
		}
		if valid && receipt == "" && x.Spec.Action == "Resume" {
			return e.requestResume(ctx, g, x)
		}
		if !adopted && receipt == "" && (s.Phase == "Running" || s.StartedAt != nil || len(s.Entries) > 0) {
			return nil
		}
		result, reason := "Failed", "UnsupportedFeature"
		if receipt != "" {
			result, reason = "Succeeded", receipt
			if receipt == "ResumeRejected" || receipt == "RetirementBlocked" {
				result = "Failed"
			}
		} else if !valid {
			reason = "InvalidSpec"
		} else if x.Spec.Action == "Freeze" || x.Spec.Action == "Unfreeze" {
			reason = "StaleConfirmation"
			if g != nil && g.DeletionTimestamp == nil && !g.Status.Retired && !g.Status.Retiring && g.Status.PendingAction == "" && g.Status.GatewayUID == string(g.UID) {
				prev := g.DeepCopy().Status
				if changeFreeze(g, x.Spec) {
					result, reason = "Succeeded", x.Spec.Action
					g.Status.PendingAction = id
					g.Status.ActionReceipt = reason
					if err := e.save(ctx, g, prev); err != nil {
						return err
					}
				}
			}
		} else if x.Spec.Action == "ConfirmCapabilities" {
			reason = "StaleConfirmation"
			if !adopted && usable && g != nil && g.DeletionTimestamp == nil &&
				!g.Status.Retiring && !g.Status.Retired && !g.Status.DeviceRetiring && g.Status.PendingAction == "" &&
				g.Status.ConfirmationID != "" && g.Status.ConfirmationID == string(x.Spec.ConfirmationID) {
				prev := g.Status
				g.Status.ConfirmedBy = id
				g.Status.PendingAction = id
				g.Status.ConfirmationID = fresh()
				if err := e.save(ctx, g, prev); err != nil {
					return err
				}
				adopted = true
			}
			if adopted {
				result = "Succeeded"
				reason = "Confirmed"
			}
		}
		now := meta.Now()
		start := s.StartedAt
		if start == nil {
			start = &now
		}
		*s = api.NATGatewayActionStatus{ObservedGeneration: x.Generation, StartedAt: start, FinishedAt: &now, Phase: "Completed", Result: result, Reason: reason}
		for _, entry := range x.Spec.Entries {
			s.Entries = append(s.Entries, api.ActionEntry{CleanupEntry: entry, Result: result, Reason: reason})
		}
		if err := e.Client.Status().Update(ctx, x); err != nil {
			return err
		}
	}
	if g != nil && g.Status.PendingAction == id && (adopted || g.Status.ActionReceipt != "") {
		prev := g.Status
		g.Status.PendingAction = ""
		g.Status.ActionReceipt = ""
		if err := e.save(ctx, g, prev); err != nil {
			return err
		}
	}
	return nil
}
