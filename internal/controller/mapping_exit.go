package controller

import (
	"context"

	api "external-nat.clemon.icu/controller/api/v1alpha1"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (e *Engine) complete(ctx context.Context, a *api.NATMapping, db inventory) error {
	uid := string(a.UID)
	if a.DeletionTimestamp == nil || !hasNATFinalizer(a) || a.Status.StartedUID != uid {
		return nil
	}
	r := db[uid]
	at := stamp(a.DeletionTimestamp.Time)
	if r != nil {
		if len(r.Entries) > 0 || r.binding() != a.Status.StartBinding {
			return nil
		}
		if r.Deletion == "" {
			r.Deletion = at
			if err := e.persist(ctx, r); err != nil {
				return err
			}
		}
		if r.Deletion != at {
			return errSync
		}
		if a.Status.CompletedUID == "" {
			a.Status.CompletedUID = uid
			a.Status.CompletedDeletion = at
			_ = e.Client.Status().Update(ctx, a)
			var got api.NATMapping
			if e.Reader.Get(ctx, client.ObjectKeyFromObject(a), &got) != nil || string(got.UID) != uid || got.Status.CompletedUID != uid || got.Status.CompletedDeletion != at || got.Status.StartBinding != r.binding() {
				return errSync
			}
		}
		return e.removeRecord(ctx, r)
	}
	if a.Status.CompletedUID != uid || a.Status.CompletedDeletion != at || a.Status.StartBinding == "" || !e.sameRecords(ctx, db) {
		return errSync
	}
	return e.mark(ctx, a, false)
}
