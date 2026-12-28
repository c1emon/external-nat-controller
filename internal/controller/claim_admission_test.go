//go:build integration

package controller

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	admission "k8s.io/api/admissionregistration/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	yamlstream "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

func installClaimManifest(t *testing.T, c client.Client, path string) {
	t.Helper()
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	dec := yamlstream.NewYAMLOrJSONDecoder(f, 4096)
	for {
		var obj unstructured.Unstructured
		err := dec.Decode(&obj)
		if err == io.EOF {
			return
		}
		must(t, err)
		must(t, c.Create(t.Context(), &obj))
	}
}

const claimPolicyName = "claims.incus-lb.clemon.icu"
const labConsumerPatch = "../../experiments/m4-claim-consumer.yaml"

func deniedByPolicy(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy") && strings.Contains(err.Error(), claimPolicyName)
}

func installClaimPolicy(t *testing.T, cfg *rest.Config, admin client.Client) client.Client {
	return installClaimPolicyPatch(t, cfg, admin, filepath.Join(lbClaimsDir(t), "../examples/consumer-patch.yaml"))
}

func installClaimPolicyPatch(t *testing.T, cfg *rest.Config, admin client.Client, path string) client.Client {
	ctx := t.Context()
	setup, err := client.New(cfg, client.Options{})
	must(t, err)
	dir := lbClaimsDir(t)
	installClaimManifest(t, setup, filepath.Join(dir, "admission.yaml"))
	patch, err := os.ReadFile(path)
	must(t, err)
	raw, err := yaml.YAMLToJSON(patch)
	must(t, err)
	must(t, setup.Patch(ctx, &admission.ValidatingAdmissionPolicy{ObjectMeta: meta.ObjectMeta{Name: claimPolicyName}}, client.RawPatch(types.JSONPatchType, raw)))

	// Verify a Deny binding with an authorized caller before granting access.
	ordinary := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"vip": "192.0.2.10"}}}
	ordinary.SetGroupVersionKind(claimGV.WithKind("VIPReservationClaim"))
	ordinary.SetName("ext-nat-unauthorized")
	eventually(t, "Claim admission not enforced", func() bool {
		return deniedByPolicy(admin.Create(ctx, ordinary.DeepCopy(), client.DryRunAll))
	})
	ordinary.SetName("ordinary")
	must(t, admin.Create(ctx, ordinary, client.DryRunAll))
	installClaimManifest(t, setup, filepath.Join(dir, "rbac.yaml"))
	return setup
}

// Use the manager's actual requester and one endpoint of the verified Service.
// An admin's forbidden ext-nat- request alone also passes with no consumers.
func checkPairAdmission(t *testing.T, cfg *rest.Config, admin client.Client, svc *core.Service) {
	t.Helper()
	if cfg.Impersonate.UserName != fixtureController {
		t.Fatal("unexpected Claim requester")
	}
	nat, err := client.New(cfg, client.Options{Scheme: admin.Scheme()})
	must(t, err)
	v := responsibility{Service: client.ObjectKeyFromObject(svc)}
	v.Owner.ServiceUID, v.Owner.Class = string(svc.UID), *svc.Spec.LoadBalancerClass
	v.Mapping.TargetAddress = svc.Status.LoadBalancer.Ingress[0].IP
	v.Mapping.Protocol, v.Mapping.TargetPort = string(svc.Spec.Ports[0].Protocol), uint16(svc.Spec.Ports[0].Port)
	v.initializeReservation(fixtureController, nil)
	x := &VIPReservationClaim{
		ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), Finalizers: []string{finalizer},
			Annotations: map[string]string{unstarted: "v1", termKey: "preflight", purpose: "edge"}},
		Spec: v.claimSpec(),
	}
	eventually(t, "NAT Explicit Reserve dry-run failed, check consumer admission and RBAC", func() bool {
		return nat.Create(t.Context(), x.DeepCopy(), client.DryRunAll) == nil
	})
	x.Spec.RequireAllocated = false
	if !deniedByPolicy(nat.Create(t.Context(), x, client.DryRunAll)) {
		t.Fatal("NAT consumer restrictions not enforced")
	}
}

func claimActor(t *testing.T, cfg *rest.Config, admin client.Client, user string) client.Client {
	conf := rest.CopyConfig(cfg)
	conf.Impersonate.UserName = user
	c, err := client.New(conf, client.Options{Scheme: admin.Scheme()})
	must(t, err)
	return c
}

func simulatedLB(t *testing.T, cfg *rest.Config, admin client.Client) client.Client {
	return claimActor(t, cfg, admin, "system:serviceaccount:incus-lb-system:incus-lb-controller")
}

func seedProtection(t *testing.T, lb client.Client, c *VIPReservationClaim) {
	ctx := t.Context()
	data, err := json.Marshal(map[string]any{"metadata": map[string]string{"resourceVersion": c.ResourceVersion}, "status": map[string]any{
		"result": "Pending", "observedGeneration": c.Generation, "requestID": c.Spec.RequestID,
		"protection": map[string]any{"version": "v1", "deploymentUID": "lb", "claimUID": c.UID,
			"generation": c.Generation, "history": "Unconfirmed", "requestID": c.Spec.RequestID, "vip": c.Spec.VIP},
	}})
	must(t, err)
	must(t, lb.Status().Patch(ctx, c, client.RawPatch(types.MergePatchType, data)))
}

func writeReceipt(t *testing.T, lb client.Client, c *VIPReservationClaim, result, id string, gen int64) {
	ctx := t.Context()
	data, err := json.Marshal(map[string]any{"metadata": map[string]string{"resourceVersion": c.ResourceVersion}, "status": VIPReservationClaimStatus{Result: result, RequestID: id, ObservedGeneration: gen}})
	must(t, err)
	must(t, lb.Status().Patch(ctx, c, client.RawPatch(types.MergePatchType, data)))
}

// Exercise the actual shared admission policy and the consumer's shipped
// permissions. Only the LB's status transitions are simulated.
func TestClaimAdmission(t *testing.T) {
	ctx := t.Context()
	cfg, admin := localAPIAt(t, "", true)
	setup := installClaimPolicy(t, cfg, admin)
	installClaimManifest(t, setup, "../../config/examples/claim-consumer.yaml")
	// Grant the second test consumer the same verbs, so cross-consumer
	// failures prove admission isolation rather than missing RBAC.
	must(t, setup.Create(ctx, &rbac.ClusterRoleBinding{
		ObjectMeta: meta.ObjectMeta{Name: "other-consumer"},
		RoleRef:    rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "ClusterRole", Name: "external-nat-claim-consumer"},
		Subjects:   []rbac.Subject{{Kind: "ServiceAccount", Namespace: "example", Name: "consumer"}},
	}))
	const natUser = fixtureController
	const otherUser = "system:serviceaccount:example:consumer"
	nat, other := claimActor(t, cfg, admin, natUser), claimActor(t, cfg, admin, otherUser)
	lb := simulatedLB(t, cfg, admin)
	denyPolicy := func(err error) {
		t.Helper()
		if !deniedByPolicy(err) {
			t.Fatalf("expected shared admission denial, got %v", err)
		}
	}
	denyRBAC := func(err error) {
		t.Helper()
		if !apierrors.IsForbidden(err) || deniedByPolicy(err) {
			t.Fatalf("expected RBAC denial, got %v", err)
		}
	}
	template := &VIPReservationClaim{
		ObjectMeta: meta.ObjectMeta{Name: "ext-nat-631b71ced4ed8c9c028f48a8467be54f6abaad2f44da2755a7770c6e",
			Annotations: map[string]string{unstarted: "v1", termKey: "test"}, Finalizers: []string{finalizer}},
		Spec: VIPReservationClaimSpec{
			Requester: natUser, ServiceRef: &ClaimReference{Namespace: "git", Name: "git-server", UID: "original"},
			VIP: "192.0.2.10", Protocol: "TCP", ServicePort: 443, LoadBalancerClass: fixtureLBClass,
			RequireAllocated: true, ReleasePolicy: "Explicit", Intent: "Reserve", RequestID: "reserve-1",
		},
	}
	eventually(t, "consumer permissions not active", func() bool {
		return nat.Create(ctx, template.DeepCopy(), client.DryRunAll) == nil
	})
	for _, alter := range []func(*VIPReservationClaim){
		func(x *VIPReservationClaim) { delete(x.Annotations, unstarted) },
		func(x *VIPReservationClaim) { x.Annotations[unstarted] = "v2" },
		func(x *VIPReservationClaim) { x.Name = "ext-example-spoof" },
		func(x *VIPReservationClaim) { x.Spec.Requester = otherUser },
		func(x *VIPReservationClaim) { x.Finalizers = nil },
		func(x *VIPReservationClaim) { x.Spec.RequireAllocated = false },
		func(x *VIPReservationClaim) { x.Spec.LoadBalancerClass = "other" },
	} {
		x := template.DeepCopy()
		alter(x)
		denyPolicy(nat.Create(ctx, x, client.DryRunAll))
	}
	c := template.DeepCopy()
	must(t, nat.Create(ctx, c))
	second := template.DeepCopy()
	second.Name, second.Spec.Requester, second.Finalizers = "ext-example-test", otherUser, []string{"example.org/protection"}
	must(t, other.Create(ctx, second))
	denyPolicy(other.Delete(ctx, c))
	denyPolicy(nat.Delete(ctx, second))
	denyPolicy(nat.Update(ctx, second.DeepCopy()))
	denyRBAC(nat.Status().Update(ctx, c.DeepCopy()))
	denyRBAC(nat.Status().Patch(ctx, c.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(`{"status":{"result":"Reserved"}}`))))
	denyRBAC(nat.DeleteAllOf(ctx, &VIPReservationClaim{}, client.DryRunAll))
	denyPolicy(nat.Delete(ctx, c, client.PropagationPolicy(meta.DeletePropagationForeground)))

	x := c.DeepCopy()
	x.Annotations[unstarted] = "v2"
	denyPolicy(nat.Update(ctx, x))
	delete(x.Annotations, unstarted)
	denyPolicy(nat.Update(ctx, x))
	consume := func() error {
		next := c.DeepCopy()
		delete(next.Annotations, unstarted)
		return lb.Patch(ctx, next, client.MergeFromWithOptions(c, client.MergeFromWithOptimisticLock{}))
	}
	denyPolicy(consume())
	c.Annotations[termKey] = "new-term"
	must(t, nat.Update(ctx, c))
	// The consumer type intentionally omits LB progress. Use the status
	// subresource to seed the actual prerequisite for consuming unstarted.
	initialize := func() {
		t.Helper()
		seedProtection(t, lb, c)
		bad := c.DeepCopy()
		delete(bad.Annotations, unstarted)
		bad.Spec.Intent, bad.Spec.RequestID = "Release", "unauthorized-release"
		denyPolicy(lb.Patch(ctx, bad, client.MergeFromWithOptions(c, client.MergeFromWithOptimisticLock{})))
		must(t, consume())
	}
	initialize()
	key := client.ObjectKeyFromObject(c)
	c = new(VIPReservationClaim)
	must(t, nat.Get(ctx, key, c))
	if _, present := c.Annotations[unstarted]; present || c.Annotations[termKey] != "new-term" {
		t.Fatal("LB did not remove only the initial evidence")
	}
	x = c.DeepCopy()
	x.Annotations[unstarted] = "v1"
	denyPolicy(nat.Update(ctx, x))
	receipt := func(result, id string, gen int64) {
		t.Helper()
		writeReceipt(t, lb, c, result, id, gen)
	}
	renew := func() error {
		next := c.DeepCopy()
		next.Spec.RequestID = "reserve-2"
		return nat.Update(ctx, next)
	}
	receipt("Unknown", c.Spec.RequestID, c.Generation)
	denyPolicy(renew())
	receipt("Invalidated", "wrong", c.Generation)
	denyPolicy(renew())
	receipt("Invalidated", c.Spec.RequestID, c.Generation+1)
	denyPolicy(renew())
	receipt("Invalidated", c.Spec.RequestID, c.Generation)
	must(t, renew())
	must(t, nat.Get(ctx, key, c))
	c.Spec.Intent, c.Spec.RequestID = "Release", "release-1"
	must(t, nat.Update(ctx, c))
	x = c.DeepCopy()
	x.Spec.RequestID = "release-2"
	if err := nat.Update(ctx, x); !apierrors.IsInvalid(err) {
		t.Fatalf("expected immutable Release ID, got %v", err)
	}
	receipt("Released", c.Spec.RequestID, c.Generation-1)
	x = c.DeepCopy()
	x.Finalizers = nil
	denyPolicy(nat.Update(ctx, x))
	receipt("Released", c.Spec.RequestID, c.Generation)
	c.Finalizers = nil
	must(t, nat.Update(ctx, c))
	must(t, nat.Delete(ctx, c, client.Preconditions{UID: &c.UID, ResourceVersion: &c.ResourceVersion}))
	if err := nat.Get(ctx, key, &VIPReservationClaim{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected original Claim deleted, got %v", err)
	}
	must(t, other.Get(ctx, client.ObjectKeyFromObject(second), &VIPReservationClaim{}))

	// Even a fresh Invalidated receipt cannot reopen a terminating Claim.
	c = template.DeepCopy()
	must(t, nat.Create(ctx, c))
	initialize()
	must(t, nat.Delete(ctx, c))
	c = new(VIPReservationClaim)
	must(t, nat.Get(ctx, key, c))
	receipt("Invalidated", c.Spec.RequestID, c.Generation)
	denyPolicy(renew())
	c.Spec.Intent, c.Spec.RequestID = "Release", "release-while-deleting"
	must(t, nat.Update(ctx, c))

	// Handoff before the LB has initialized the first Reserve.
	early := template.DeepCopy()
	early.Name = "ext-nat-early"
	must(t, nat.Create(ctx, early))
	early.Spec.Intent, early.Spec.RequestID = "Release", "early-release"
	must(t, nat.Update(ctx, early))
	if early.Annotations[unstarted] != "v1" {
		t.Fatal("early Release lost the initial evidence")
	}
}
