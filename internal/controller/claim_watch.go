package controller

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"external-nat.clemon.icu/controller/internal/claim"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// Keep this watch out of the manager's cache readiness barrier. A broken
// Claim API must not prevent startup, webhook service or safe withdrawal.
func watchClaims(m ctrl.Manager, synced *atomic.Bool, user string) (<-chan event.GenericEvent, error) {
	c, err := client.NewWithWatch(m.GetConfig(), client.Options{Scheme: m.GetScheme()})
	if err != nil {
		return nil, err
	}
	ch := make(chan event.GenericEvent, 1)
	wake := func() {
		select {
		case ch <- event.GenericEvent{Object: &claim.VIPReservationClaim{}}:
		default:
		}
	}
	var lastFailure string
	report := func(ctx context.Context, stage string, err error) {
		failure := stage + "/" + claimFailure(err)
		if ctx.Err() == nil && failure != lastFailure {
			slog.Warn("Claim observation unavailable", "failure", failure)
			lastFailure = failure
		}
	}
	run := func(ctx context.Context) {
		var list claim.VIPReservationClaimList
		if err := c.List(ctx, &list); err != nil {
			report(ctx, "list", err)
			return
		}
		w, err := c.Watch(ctx, &claim.VIPReservationClaimList{}, &client.ListOptions{Raw: &meta.ListOptions{ResourceVersion: list.ResourceVersion}})
		if err != nil {
			report(ctx, "watch", err)
			return
		}
		defer w.Stop()
		if lastFailure != "" {
			slog.Info("Claim watch reconnected")
			lastFailure = ""
		}
		synced.Store(true)
		defer synced.Store(false)
		wake()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-w.ResultChan():
				if !ok {
					return
				}
				if ev.Type == watch.Error {
					report(ctx, "stream", apierrors.FromObject(ev.Object))
					return
				}
				if x, ok := ev.Object.(*claim.VIPReservationClaim); ok && (strings.HasPrefix(x.Name, claim.Prefix) || x.Spec.Requester == user) {
					wake()
				}
			}
		}
	}
	return ch, m.Add(manager.RunnableFunc(func(ctx context.Context) error {
		for ctx.Err() == nil {
			run(ctx)
			wake()
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Second):
			}
		}
		return nil
	}))
}

func (e *Engine) watchReady() bool { return e.claimSynced.Load() }
