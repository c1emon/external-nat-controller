//go:build integration

package controller

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The standalone manifest is also the RBAC fixture installed by envtest.
// Check both installation paths against the same complete rule.
func checkClaimConsumer(t *testing.T, objects chartObjects, subject rbac.Subject) {
	t.Helper()
	const name = "external-nat-claim-consumer"
	var role rbac.ClusterRole
	must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objects.find(t, "ClusterRole", name).Object, &role))
	want := []rbac.PolicyRule{{
		APIGroups: []string{"incus-lb.clemon.icu"},
		Resources: []string{"vipreservationclaims"},
		Verbs:     []string{"create", "delete", "get", "list", "update", "watch"},
	}}
	for _, rule := range role.Rules {
		slices.Sort(rule.Verbs)
	}
	if role.AggregationRule != nil || !reflect.DeepEqual(role.Rules, want) {
		t.Fatalf("unexpected Claim consumer rules: %v", role.Rules)
	}
	var binding rbac.ClusterRoleBinding
	must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objects.find(t, "ClusterRoleBinding", name).Object, &binding))
	ref := rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "ClusterRole", Name: name}
	if binding.RoleRef != ref || !slices.Equal(binding.Subjects, []rbac.Subject{subject}) {
		t.Fatal("unexpected Claim consumer binding")
	}
}

func TestInstallRendering(t *testing.T) {
	const name = "external-nat-controller"
	const vmURL = "webhook.url=https://nat.example.org:9443,controllerUser="
	for _, flags := range []string{
		"gateway=edge,serviceAccount.create=false",
		"gateway=edge,serviceAccount.name=default",
		"gateway=edge,serviceAccount.name=Invalid",
		"gateway=edge,serviceAccount.create=maybe",
		vmURL + "vm,serviceAccount.name=custom",
		vmURL + "vm,serviceAccount.create=false",
		vmURL + "system:serviceaccount:other:default",
		vmURL + "system:serviceaccount:default:default,claimAccess=true",
	} {
		rejectChart(t, flags)
	}
	t.Run("standalone", func(t *testing.T) {
		data, err := os.ReadFile("../../config/examples/claim-consumer.yaml")
		must(t, err)
		objects := decodeChart(t, data)
		if len(objects) != 2 {
			t.Fatalf("expected only Claim role and binding, got %d objects", len(objects))
		}
		checkClaimConsumer(t, objects, rbac.Subject{Kind: "ServiceAccount", Namespace: "external-nat-system", Name: name})
	})
	for _, tc := range []struct {
		name, flags, user string
		replicas          int32
		claims            bool
	}{
		{"default", "gateway=edge", "system:serviceaccount:default:" + name, 2, false},
		{"single", "gateway=edge,replicaCount=1,claimAccess=true", "system:serviceaccount:default:" + name, 1, true},
		{"managed SA", "gateway=edge,claimAccess=true,serviceAccount.name=nat.writer", "system:serviceaccount:default:nat.writer", 2, true},
		{"external SA", "gateway=edge,claimAccess=true,serviceAccount.create=false,serviceAccount.name=custom", "system:serviceaccount:default:custom", 2, true},
		{"VM", vmURL + "nat-vm", "nat-vm", 0, false},
		{"VM claims", vmURL + fixtureController + ",claimAccess=true", fixtureController, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := renderRegistration(t, "--set", tc.flags)
			want := rbac.Subject{Kind: "User", APIGroup: rbac.GroupName, Name: tc.user}
			if ns, sa, ok := strings.Cut(strings.TrimPrefix(tc.user, "system:serviceaccount:"), ":"); ok {
				want = rbac.Subject{Kind: "ServiceAccount", Namespace: ns, Name: sa}
			}
			var claimAccess, created bool
			for _, obj := range objects {
				switch obj.GetKind() {
				case "ServiceAccount":
					if created || obj.GetName() != want.Name || obj.GetNamespace() != want.Namespace {
						t.Fatal("wrong ServiceAccount")
					}
					created = true
				case "Service", "Deployment":
					if tc.replicas == 0 {
						t.Fatalf("VM owns %s", obj.GetKind())
					}
				case "ClusterRoleBinding", "RoleBinding":
					var binding rbac.RoleBinding
					must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &binding))
					if !slices.Equal(binding.Subjects, []rbac.Subject{want}) {
						t.Fatalf("wrong identity on %s", obj.GetName())
					}
				case "ClusterRole":
					var role rbac.ClusterRole
					must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &role))
					for _, rule := range role.Rules {
						if slices.Contains(rule.APIGroups, "incus-lb.clemon.icu") || slices.Contains(rule.APIGroups, "*") {
							if role.Name != "external-nat-claim-consumer" || claimAccess {
								t.Fatal("unexpected LB permissions")
							}
							claimAccess = true
						}
					}
				case "ConfigMap":
					t.Fatalf("unexpected ConfigMap %s", obj.GetName())
				case "ValidatingWebhookConfiguration":
					if !strings.Contains(fmt.Sprint(obj.Object), fmt.Sprintf("request.userInfo.username == %q", tc.user)) {
						t.Fatal("webhook identity mismatch")
					}
				case "Role", "Certificate":
				default:
					t.Fatalf("unexpected chart resource %s", obj.GetKind())
				}
			}
			if created != (tc.replicas > 0 && !strings.Contains(tc.flags, "serviceAccount.create=false")) {
				t.Fatal("unexpected ServiceAccount ownership")
			}
			if claimAccess != tc.claims {
				t.Fatal("Claim permissions differ from claimAccess")
			}
			objects.find(t, "ClusterRoleBinding", name)
			objects.find(t, "RoleBinding", name)
			if tc.claims {
				checkClaimConsumer(t, objects, want)
			}
			if tc.replicas == 0 {
				return
			}
			var d apps.Deployment
			must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objects.find(t, "Deployment", name).Object, &d))
			var svc core.Service
			must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objects.find(t, "Service", "external-nat-webhook").Object, &svc))
			pod := d.Spec.Template.Spec
			if ptr.Deref(d.Spec.Replicas, 0) != tc.replicas || pod.ServiceAccountName != want.Name || len(svc.Spec.Selector) == 0 || !maps.Equal(svc.Spec.Selector, d.Spec.Template.Labels) || len(pod.Containers) != 1 {
				t.Fatal("deployment and webhook service mismatch")
			}
			sc := pod.SecurityContext
			if sc == nil || !ptr.Deref(sc.RunAsNonRoot, false) || ptr.Deref(sc.RunAsUser, 0) != 65532 || ptr.Deref(sc.RunAsGroup, 0) != 65532 || ptr.Deref(sc.FSGroup, 0) != 65532 {
				t.Fatal("expected non-root Pod and Secret group")
			}
			c := pod.Containers[0]
			if c.Image != "ghcr.io/c1emon/external-nat-controller:dev" || !slices.Equal(c.Command, []string{"/controller"}) || c.SecurityContext == nil || !ptr.Deref(c.SecurityContext.ReadOnlyRootFilesystem, false) || ptr.Deref(c.SecurityContext.AllowPrivilegeEscalation, true) {
				t.Fatal("unexpected controller image, command or container security")
			}
			for _, arg := range []string{"--gateway=edge", "--namespace=default", "--controller-user=" + tc.user, fmt.Sprintf("--claim-access=%t", tc.claims), "--cert-dir=/etc/external-nat/tls"} {
				if !slices.Contains(c.Args, arg) {
					t.Errorf("missing %s", arg)
				}
			}
			if c.ReadinessProbe == nil || c.ReadinessProbe.HTTPGet == nil || c.ReadinessProbe.HTTPGet.Path != "/readyz" || c.ReadinessProbe.HTTPGet.Port.IntVal != 8081 {
				t.Fatal("wrong readiness endpoint")
			}
			if len(pod.Volumes) != 1 || pod.Volumes[0].Secret == nil || pod.Volumes[0].Secret.SecretName != "external-nat-webhook-tls" || len(c.VolumeMounts) != 1 {
				t.Fatal("missing webhook TLS volume")
			}
			m := c.VolumeMounts[0]
			if m.Name != pod.Volumes[0].Name || m.MountPath != "/etc/external-nat/tls" || !m.ReadOnly || m.SubPath != "" || m.SubPathExpr != "" {
				t.Fatal("expected read-only, rotatable TLS directory")
			}
		})
	}
}

// Apply the rendered resource sets against the isolated API server. No Helm
// release state, kubelet, cert-manager or running controller is involved.
func TestInstallPreservesState(t *testing.T) {
	cfg, c := localAPI(t)
	ctx := t.Context()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	must(t, os.WriteFile(ca, cfg.CAData, 0600))
	args := []string{"--set-string", "gateway=edge", "--set", "webhook.certManager.enabled=false", "--set-file", "webhook.caBundle=" + ca}
	install := renderRegistration(t, args...)
	upgrade := renderRegistration(t, append(args, "--is-upgrade", "--set", "replicaCount=1")...)
	source := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}}
	snapshot := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: SnapshotName, Namespace: "default"}, Data: map[string]string{"source": "old/1", "policy.yaml": fixturePolicy("Cooperative"), claimRequesterKey: fixtureController}}
	port := intstr.FromInt(443)
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "app", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
	must(t, c.Create(ctx, source))
	must(t, c.Create(ctx, snapshot))
	must(t, c.Create(ctx, app))
	// A sentinel is sufficient here. Journal decoding is tested separately.
	log := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: prefix + string(app.UID), Namespace: "default"}, Data: map[string][]byte{"journal": []byte("pending")}}
	must(t, c.Create(ctx, log))
	check := func() {
		t.Helper()
		for _, obj := range []client.Object{source, snapshot, app, log} {
			got := obj.DeepCopyObject().(client.Object)
			must(t, c.Get(ctx, client.ObjectKeyFromObject(obj), got))
			if got.GetUID() != obj.GetUID() || got.GetResourceVersion() != obj.GetResourceVersion() {
				t.Fatalf("installation touched %s", obj.GetName())
			}
		}
	}
	apply := func(objects chartObjects) {
		t.Helper()
		for _, obj := range objects {
			if obj.GetKind() == "ConfigMap" {
				t.Fatalf("unexpected ConfigMap %s", obj.GetName())
			}
			must(t, c.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj.DeepCopy()), client.FieldOwner("install-test")))
		}
		check()
	}
	apply(install)
	apply(upgrade)
	for _, obj := range upgrade {
		must(t, c.Delete(ctx, obj))
	}
	check()
	apply(install)
}
