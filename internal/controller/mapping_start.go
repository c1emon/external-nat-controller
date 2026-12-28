package controller

import (
	"context"
	"encoding/json"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"slices"
)

const finalizer = "external-nat.clemon.icu/protection"
const termKey = "external-nat.clemon.icu/term"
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
	if !add && errors.IsNotFound(err) {
		return nil
	}
	if err != nil || a.GetUID() != uid || a.GetGeneration() != gen || hasNATFinalizer(a) != add || add && a.GetDeletionTimestamp() != nil {
		return errSync
	}
	return nil
}

// Count the complete objects including metadata. Budget one bounded static
// endpoint per choice plus operation, evidence and handoff space.
func appFits(a *api.NATMapping, n int64) bool {
	if n < 0 || n > mapping.MaxChoices {
		return false
	}
	app, err := json.Marshal(a)
	return err == nil && int64(len(app))+32768+n*1024 <= 1<<20
}
func fits(a *api.NATMapping, r *record, n int64) bool {
	if !appFits(a, n) {
		return false
	}
	reserve := 32768 + len(r.Entries)*1536 + max(0, int(n)-len(r.Entries))*3584
	return recordFits(r, reserve)
}
func recordFits(r *record, reserve int) bool {
	s := r.secret.DeepCopy()
	data, err := encode(r.journal)
	s.Data = data
	if err != nil {
		return false
	}
	size := 0
	for _, v := range s.Data {
		size += len(v)
	}
	raw, err := json.Marshal(s)
	return err == nil && size+reserve <= 1<<20 && len(raw)+(reserve*4+2)/3 < 1500<<10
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
func (e *Engine) capacity(ctx context.Context, a *api.NATMapping, n int64) bool {
	if a.Status.StartedUID == "" {
		return a.Status.StartBinding == "" && appFits(a, n) && n*3584+32768 <= 1<<20
	}
	if n < 0 {
		return false
	}
	var s core.Secret
	if e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: prefix + string(a.UID)}, &s) != nil {
		return false
	}
	r, err := decode(&s)
	if err != nil || a.Status.StartedUID != string(a.UID) || r.App != client.ObjectKeyFromObject(a) ||
		r.UID == "" || r.binding() != a.Status.StartBinding {
		return false
	}
	// A reduction can request no new slots. Keep reserving both status
	// and journal space for every existing entry, including pending cleanup.
	return fits(a, r, max(n, int64(len(r.Entries))))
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
