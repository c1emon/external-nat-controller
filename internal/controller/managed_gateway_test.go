package controller

import (
	"errors"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestManagedGatewaySelection(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	previous := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "previous"}}
	ctx := t.Context()
	for _, tc := range []struct {
		name                                 string
		protected, pending, entries, blocked bool
	}{
		{name: "untouched"},
		{name: "protected", protected: true, blocked: true},
		{name: "read without closure", pending: true, blocked: true},
		{name: "orphan journal", entries: true, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := previous.DeepCopy()
			if tc.protected {
				old.Finalizers = []string{finalizer}
			}
			if tc.pending {
				old.Status.PendingRound = "pending"
			}
			builder := fake.NewClientBuilder().WithScheme(scheme)
			db := inventory{}
			if tc.entries {
				db["app"] = &record{journal: journal{Gateway: old.Name, Entries: map[string]*responsibility{"entry": {}}}}
			} else {
				builder.WithObjects(old)
			}
			e := &Engine{Store: &Store{Reader: builder.Build()}}
			if err := e.checkSelection(ctx, "edge", db); (err != nil) != tc.blocked || tc.blocked && !errors.Is(err, errGatewaySelection) {
				t.Fatalf("unexpected selection result: %v", err)
			}
			if err := e.checkSelection(ctx, old.Name, db); err != nil {
				t.Fatal("original selection must be able to recover", err)
			}
		})
	}
}
