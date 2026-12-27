//go:build integration

package controller

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A removed API route returns 404 on both the item and collection URLs.
type missingClaimRoute struct{ client.Reader }

func (r missingClaimRoute) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if _, ok := o.(*VIPReservationClaim); ok {
		return apierrors.NewNotFound(claimGV.WithResource("vipreservationclaims").GroupResource(), key.Name)
	}
	return r.Reader.Get(ctx, key, o, opts...)
}

func (r missingClaimRoute) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*VIPReservationClaimList); ok {
		return apierrors.NewNotFound(claimGV.WithResource("vipreservationclaims").GroupResource(), "")
	}
	return r.Reader.List(ctx, list, opts...)
}

type deniedClaimUpdates struct {
	client.Writer
	attempts int
}

func (w *deniedClaimUpdates) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if x, ok := obj.(*VIPReservationClaim); ok {
		w.attempts++
		return apierrors.NewForbidden(claimGV.WithResource("vipreservationclaims").GroupResource(), x.Name, errors.New("denied"))
	}
	return w.Writer.Update(ctx, obj, opts...)
}

// Inject stale or inconsistent reads without asking the API server to
// mutate immutable fields or allowing a test to write them to the fixture.
type claimReadFault struct {
	client.Reader
	change func(*VIPReservationClaim)
}

func (f claimReadFault) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := f.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if x, ok := obj.(*VIPReservationClaim); ok {
		if f.change == nil {
			return context.DeadlineExceeded
		}
		f.change(x)
	}
	return nil
}
