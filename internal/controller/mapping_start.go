package controller

import (
	"context"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const finalizer = "external-nat.clemon.icu/protection"
const termKey = claim.TermAnnotation
const releaseKey = "external-nat.clemon.icu/release"

func hasNATFinalizer(a client.Object) bool { return slices.Contains(a.GetFinalizers(), finalizer) }
func (e *Engine) mark(ctx context.Context, a client.Object, add bool) error {
	if add && a.GetDeletionTimestamp() != nil {
		return errSync
	}
	uid, gen := a.GetUID(), a.GetGeneration()
	if uid == "" || a.GetResourceVersion() == "" {
		return errSync
	}
	if hasNATFinalizer(a) != add {
		o := a.DeepCopyObject().(client.Object)
		f := o.GetFinalizers()
		if add {
			f = append(f, finalizer)
		} else {
			f = slices.DeleteFunc(f, func(v string) bool { return v == finalizer })
		}
		o.SetFinalizers(f)
		_ = e.Writer.Update(ctx, o)
	}
	err := e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a)
	if !add && apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil || a.GetUID() != uid || a.GetGeneration() != gen || hasNATFinalizer(a) != add || add && a.GetDeletionTimestamp() != nil {
		return errSync
	}
	return nil
}

func (e *Engine) start(ctx context.Context, a *api.NATMapping, g *api.NATGateway, db inventory, n int64) error {
	uid := string(a.UID)
	r := db[uid]
	if r == nil {
		if a.Status.StartedUID != "" {
			return errSync
		}
		r = newRecord(e.Namespace, a, g)
	}
	if r.App != client.ObjectKeyFromObject(a) || r.GatewayUID != string(g.UID) || r.Connection != connection(g.Spec) || !hasNATFinalizer(g) || !fits(a, r, n) || a.DeletionTimestamp != nil {
		return errSync
	}
	if err := e.mark(ctx, a, true); err != nil {
		return err
	}
	if r.secret.UID == "" {
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if r.UID == "" {
		r.UID = string(r.secret.UID)
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	db[uid] = r
	if a.Status.StartedUID == "" {
		o := a.DeepCopy()
		o.Status.StartedUID = uid
		o.Status.StartBinding = r.binding()
		_ = e.Client.Status().Update(ctx, o)
		gen := a.Generation
		err := e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a)
		if err != nil || a.Generation != gen {
			return errSync
		}
	}
	if !started(a, r) {
		return errSync
	}
	return nil
}
func started(a *api.NATMapping, r *record) bool {
	return r != nil && a.DeletionTimestamp == nil && hasNATFinalizer(a) && a.Status.CompletedUID == "" && a.Status.StartedUID == string(a.UID) && r.AppUID == string(a.UID) && r.UID != "" && a.Status.StartBinding == r.binding() && string(r.secret.UID) == r.UID
}

func (e *Engine) abort(ctx context.Context, a *api.NATMapping, db inventory) error {
	var live api.NATMapping
	if e.Reader.Get(ctx, client.ObjectKeyFromObject(a), &live) != nil || live.UID != a.UID || live.DeletionTimestamp == nil || live.Status.StartedUID != "" || live.Status.StartBinding != "" {
		return errSync
	}
	if r := db[string(a.UID)]; r != nil {
		if len(r.Entries) != 0 || r.App != client.ObjectKeyFromObject(&live) {
			return errSync
		}
		return e.removeRecord(ctx, r)
	}
	return e.mark(ctx, &live, false)
}
