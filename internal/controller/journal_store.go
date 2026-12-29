package controller

import (
	"bytes"
	"context"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (e *Engine) recover(ctx context.Context) (inventory, error) {
	return e.recoverFor(ctx, "")
}

func (e *Engine) recoverFor(ctx context.Context, selected string) (inventory, error) {
	var list meta.PartialObjectMetadataList
	list.SetGroupVersionKind(core.SchemeGroupVersion.WithKind("SecretList"))
	if e.Reader.List(ctx, &list, client.InNamespace(e.Namespace)) != nil {
		return nil, errSync
	}
	db := inventory{}
	for _, m := range list.Items {
		if !strings.HasPrefix(m.Name, prefix) && m.Labels[purpose] == "" {
			continue
		}
		var s core.Secret
		if e.Reader.Get(ctx, client.ObjectKeyFromObject(&m), &s) != nil || s.UID != m.UID {
			return nil, errSync
		}
		r, err := decode(&s)
		if err != nil {
			return nil, err
		}
		db[r.AppUID] = r
	}
	var apps api.NATMappingList
	if e.Reader.List(ctx, &apps) != nil {
		return nil, errSync
	}
	for i := range apps.Items {
		a := &apps.Items[i]
		// Protection can precede journal creation or outlive its deletion.
		if selected != "" && string(a.Spec.Gateway) != selected && hasNATFinalizer(a) {
			return nil, errGatewaySelection
		}
		s := a.Status
		uid := string(a.UID)
		r := db[uid]
		if s.CompletedUID != "" {
			if s.CompletedUID != uid || s.StartedUID != uid || s.StartBinding == "" || a.DeletionTimestamp == nil || s.CompletedDeletion != stamp(a.DeletionTimestamp.Time) || r != nil && (r.Deletion != s.CompletedDeletion || len(r.Entries) > 0 || s.StartBinding != r.binding()) {
				return nil, errSync
			}
			continue
		}
		if s.StartedUID != "" || s.StartBinding != "" {
			if s.StartedUID != uid || r == nil || r.UID == "" || r.binding() != s.StartBinding || r.App != client.ObjectKeyFromObject(a) {
				return nil, errSync
			}
		} else if r != nil && len(r.Entries) > 0 {
			return nil, errSync
		}
	}
	return db, nil
}

// The snapshot RV fences all operations in the journal. Never transplant
// a mutation onto a newer RV, even after a timeout.
func (e *Engine) persist(ctx context.Context, r *record) error {
	data, err := encode(r.journal)
	if err != nil {
		return err
	}
	s := r.secret.DeepCopy()
	s.Data = data
	r.attachSources(s)
	var got core.Secret
	key := client.ObjectKeyFromObject(s)
	if s.UID == "" {
		_ = e.Writer.Create(ctx, s)
	} else {
		if e.Reader.Get(ctx, key, &got) != nil || got.UID != s.UID || got.ResourceVersion != s.ResourceVersion {
			return errSync
		}
		err := e.Writer.Update(ctx, s)
		if s.Annotations[sourceAnnotation] != "" && (apierrors.IsBadRequest(err) || apierrors.IsInvalid(err) ||
			apierrors.IsForbidden(err) || apierrors.IsRequestEntityTooLargeError(err)) {
			// A definitive rejection can be retried at the original UID/RV
			// without optional metadata. Never retry an uncertain outcome.
			fallback := r.secret.DeepCopy()
			fallback.Data = data
			delete(fallback.Annotations, sourceAnnotation)
			_ = e.Writer.Update(ctx, fallback)
		}
	}
	got = core.Secret{}
	if e.Reader.Get(ctx, key, &got) != nil || s.UID != "" && got.UID != s.UID || !bytes.Equal(got.Data["journal"], data["journal"]) {
		return errSync
	}
	if _, err = decode(&got); err != nil {
		return err
	}
	r.secret = &got
	return nil
}

func (e *Engine) changedRecord(ctx context.Context, r *record) error {
	d, err := encode(r.journal)
	if err != nil {
		return err
	}
	if bytes.Equal(d["journal"], r.secret.Data["journal"]) {
		return nil
	}
	return e.persist(ctx, r)
}

func (e *Engine) sameRecords(ctx context.Context, db inventory) bool {
	fresh, err := e.recover(ctx)
	if err != nil || len(fresh) != len(db) {
		return false
	}
	for uid, r := range db {
		f := fresh[uid]
		if f == nil || f.secret.UID != r.secret.UID || f.secret.ResourceVersion != r.secret.ResourceVersion {
			return false
		}
	}
	return true
}

func (e *Engine) removeRecord(ctx context.Context, r *record) error {
	s := r.secret
	return e.Writer.Delete(ctx, s, client.Preconditions{UID: &s.UID, ResourceVersion: &s.ResourceVersion})
}
