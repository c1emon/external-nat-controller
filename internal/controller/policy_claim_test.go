package controller

import (
	"context"
	"testing"

	"external-nat.clemon.icu/controller/internal/mapping"
	auth "k8s.io/api/authentication/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	policySA          = "system:serviceaccount:system:external-nat"
	independentPolicy = "defaultFamilies: [IPv4]\nvipReservation: {default: Independent}"
	mixedPolicy       = "defaultFamilies: [IPv4]\nvipReservation: {default: Independent, byClass: {incus-lb.clemon.icu/ovn: Cooperative}}"
)

type policyIdentity struct{ client.Writer }

func (w policyIdentity) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if review, ok := obj.(*auth.SelfSubjectReview); ok {
		review.Status.UserInfo.Username = policySA
		return nil
	}
	return w.Writer.Create(ctx, obj, opts...)
}

func claimStore(marker string) (*Store, client.Client) {
	source := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: "system", Name: PolicyName, UID: "src"}, Data: map[string]string{"policy.yaml": independentPolicy}}
	seed := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: "system", Name: SnapshotName, UID: "saved"}, Data: map[string]string{claimRequesterKey: marker}}
	c := fake.NewClientBuilder().WithObjects(source, seed).Build()
	return &Store{Reader: c, Writer: policyIdentity{c}, Namespace: "system", EnforceClaims: true, Controller: policySA}, c
}

func TestClaimRequesterTypo(t *testing.T) {
	s, c := claimStore(noClaims)
	s.ClaimAccess = true
	s.Controller = policySA + "-typo"
	changeClaimConfig(t, c, PolicyName, "policy.yaml", mixedPolicy)
	commit := func() Snapshot { return s.sync(t.Context(), func(Snapshot) bool { return true }) }
	if commit().Current || s.Read(t.Context()).claimRequester != noClaims {
		t.Fatal("persisted unverified requester")
	}
	s.Controller = policySA
	if st := commit(); !st.Current || st.claimRequester != policySA {
		t.Fatal("correction could not activate cooperation")
	}
}

func changeClaimConfig(t *testing.T, c client.Client, name, key, value string) {
	t.Helper()
	var cm core.ConfigMap
	if err := c.Get(t.Context(), client.ObjectKey{Name: name, Namespace: "system"}, &cm); err != nil {
		t.Fatal(err)
	}
	cm.Data[key] = value
	if err := c.Update(t.Context(), &cm); err != nil {
		t.Fatal(err)
	}
}

func TestClaimPolicyActivationAndExit(t *testing.T) {
	s, c := claimStore(noClaims)
	ctx := t.Context()
	commit := func() Snapshot { return s.sync(ctx, func(Snapshot) bool { return true }) }
	if !commit().Current || !s.claimReady(ctx, nil) {
		t.Fatal("seeded Independent did not start")
	}
	changeClaimConfig(t, c, PolicyName, "policy.yaml", mixedPolicy)
	if commit().Current {
		t.Fatal("activated mixed policy without access")
	}
	s.ClaimAccess = true
	if st := commit(); !st.Current || st.claimRequester != policySA {
		t.Fatal("missing requester after activation")
	}
	changeClaimConfig(t, c, PolicyName, "policy.yaml", independentPolicy)
	if st := commit(); !st.Current || st.claimRequester != policySA {
		t.Fatal("policy replacement forgot pending releases")
	}
	s.ClaimAccess = false
	if s.claimReady(ctx, nil) || s.Read(ctx).Current {
		t.Fatal("disabled access bypassed historical responsibility")
	}
	s.ClaimAccess = true
	v := &responsibility{Candidate: mapping.Candidate{Reservation: "Cooperative"}, Requester: policySA}
	db := inventory{"a": {journal: journal{Entries: map[string]*responsibility{"id": v}}}}
	if !s.claimReady(ctx, db) {
		t.Fatal("original requester cannot finish cleanup")
	}
	v.Requester = "other"
	if s.claimReady(ctx, db) {
		t.Fatal("mismatched journal requester")
	}
	v.Requester = policySA
	clean := func(context.Context, inventory) (bool, error) { return true, nil }
	if err := s.resetClaims(ctx, db, clean); err != nil || s.Read(ctx).claimRequester != policySA {
		t.Fatal("cleared marker while journal remained")
	}
	if s.resetClaims(ctx, nil, func(context.Context, inventory) (bool, error) { return false, nil }) != nil || s.Read(ctx).claimRequester != policySA {
		t.Fatal("cleared marker without drain evidence")
	}
	if err := s.resetClaims(ctx, nil, clean); err != nil {
		t.Fatal(err)
	}
	s.ClaimAccess = false
	if !s.Read(ctx).Current || !s.claimReady(ctx, nil) || s.claimReady(ctx, db) {
		t.Fatal("independent restart requires a drained inventory")
	}
}

func TestClaimPolicyMissingOrMismatchedSnapshot(t *testing.T) {
	ctx := t.Context()
	guard := func(Snapshot) bool { return true }
	s, c := claimStore(policySA)
	s.ClaimAccess = true
	if !s.sync(ctx, guard).Current {
		t.Fatal("initial snapshot")
	}
	s.Controller = policySA + "-other"
	if s.sync(ctx, guard).Current || s.claimReady(ctx, nil) {
		t.Fatal("identity drift")
	}
	changeClaimConfig(t, c, SnapshotName, claimRequesterKey, "")
	if s.sync(ctx, guard).Current || s.claimReady(ctx, nil) {
		t.Fatal("repaired missing marker")
	}
	s.ClaimAccess = false
	if err := c.Delete(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: s.Namespace, Name: SnapshotName}}); err != nil {
		t.Fatal(err)
	}
	if s.sync(ctx, guard).Current || s.claimReady(ctx, nil) {
		t.Fatal("recreated a deleted snapshot as independent")
	}
}

func TestClaimPolicyChangeDuringDrain(t *testing.T) {
	s, c := claimStore(policySA)
	s.ClaimAccess = true
	ctx := t.Context()
	if !s.sync(ctx, func(Snapshot) bool { return true }).Current {
		t.Fatal("initial snapshot")
	}
	err := s.resetClaims(ctx, nil, func(context.Context, inventory) (bool, error) {
		changeClaimConfig(t, c, PolicyName, "policy.yaml", mixedPolicy)
		return true, nil
	})
	if err == nil || s.Read(ctx).claimRequester != policySA {
		t.Fatal("drained across a source change")
	}
}

func TestDamagedClaimSnapshot(t *testing.T) {
	for _, key := range []string{"source", "policy.yaml"} {
		s, c := claimStore(noClaims)
		sync := func() bool { return s.sync(t.Context(), func(Snapshot) bool { return true }).Current }
		if !sync() {
			t.Fatal("seed")
		}
		changeClaimConfig(t, c, SnapshotName, key, "")
		if sync() || s.claimReady(t.Context(), nil) {
			t.Fatal("replaced damaged snapshot", key)
		}
	}
}
