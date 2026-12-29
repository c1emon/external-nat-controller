package controller

import (
	"context"
	"errors"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
)

var errGatewaySelection = errors.New("another gateway still has controller protection or outstanding responsibilities")

// An action may predate webhook installation. Never acknowledge an action
// that may already have started under a previous selection.
func (e *Engine) rejectUnselected(ctx context.Context, actions []api.NATGatewayAction) error {
	for i := range actions {
		a := &actions[i]
		if a.Status.Phase == "" && a.Status.StartedAt == nil && len(a.Status.Entries) == 0 {
			if !e.writer.check(ctx) {
				return errSync
			}
			if err := e.reject(ctx, a, "UnmanagedGateway"); err != nil {
				return err
			}
		}
	}
	return nil
}

// A flag change is not a handoff. The previous gateway must pass normal
// reference checks and finalization under its own selection. Check the live
// objects as well as journals: a read-only round can have no mapping record.
func (e *Engine) checkSelection(ctx context.Context, selected string, db inventory) error {
	for _, r := range db {
		if r.Gateway != selected && len(r.Entries) != 0 {
			return errGatewaySelection
		}
	}
	var list api.NATGatewayList
	if err := e.Reader.List(ctx, &list); err != nil {
		return err
	}
	for i := range list.Items {
		g := &list.Items[i]
		if g.Name != selected && (hasNATFinalizer(g) || locked(g.Status) || g.Status.Isolation != nil) {
			return errGatewaySelection
		}
	}
	return nil
}
