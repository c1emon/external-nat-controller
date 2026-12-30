//go:build integration

package controller

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	registration "k8s.io/api/admissionregistration/v1"
	authz "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type chartObjects []*unstructured.Unstructured

func renderRegistration(t *testing.T, args ...string) chartObjects {
	t.Helper()
	return renderRelease(t, "nat", args...)
}

func renderRelease(t *testing.T, name string, args ...string) chartObjects {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "helm", append([]string{"template", name, "../../charts/external-nat-controller", "--namespace", "default"}, args...)...)
	data, err := cmd.Output()
	if e, ok := err.(*exec.ExitError); ok {
		t.Fatalf("helm template: %.500s", e.Stderr)
	}
	must(t, err)
	return decodeChart(t, data)
}

func decodeChart(t *testing.T, data []byte) chartObjects {
	t.Helper()
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	var objects chartObjects
	for {
		var obj map[string]any
		if err := decoder.Decode(&obj); err == io.EOF {
			return objects
		} else {
			must(t, err)
		}
		if obj != nil {
			objects = append(objects, &unstructured.Unstructured{Object: obj})
		}
	}
}

// Keep the rendered URL and CA intact. envtest would otherwise replace both
// when preparing a service-based webhook for a local round trip.
func registeredFixture(t *testing.T, cfg *rest.Config, opts *envtest.WebhookInstallOptions) (*rest.Config, webhook.Server) {
	t.Helper()
	opts.LocalServingHost = "127.0.0.1"
	must(t, opts.PrepWithoutInstalling())
	t.Cleanup(func() { must(t, opts.Cleanup()) })
	ca := filepath.Join(t.TempDir(), "ca.pem")
	must(t, os.WriteFile(ca, opts.LocalServingCAData, 0600))
	origin := fmt.Sprintf("https://%s:%d", opts.LocalServingHost, opts.LocalServingPort)
	objects := renderRegistration(t, "--set", "controllerUser="+fixtureController, "--set", "webhook.url="+origin, "--set", "webhook.certManager.enabled=false", "--set-file", "webhook.caBundle="+ca)
	admin, err := client.New(cfg, client.Options{})
	must(t, err)
	for _, obj := range objects {
		switch obj.GetKind() {
		case "ValidatingWebhookConfiguration":
			hook := new(registration.ValidatingWebhookConfiguration)
			must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, hook))
			opts.ValidatingWebhooks = append(opts.ValidatingWebhooks, hook)
		case "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding":
			must(t, admin.Create(t.Context(), obj))
		case "Deployment", "Service", "ServiceAccount", "Certificate":
			t.Fatalf("unexpected VM resource %s", obj.GetKind())
		}
	}
	if len(opts.ValidatingWebhooks) != 1 {
		t.Fatal("missing or duplicate webhook registration")
	}
	out := rest.CopyConfig(cfg)
	out.Impersonate.UserName = fixtureController
	return out, webhook.NewServer(webhook.Options{Host: opts.LocalServingHost, Port: opts.LocalServingPort, CertDir: opts.LocalServingCertDir})
}

func TestRegistrationPermissionsAndExemptions(t *testing.T) {
	cfg, admin := localAPI(t)
	var opts envtest.WebhookInstallOptions
	cfgUser, w := registeredFixture(t, cfg, &opts)
	user, err := client.New(cfgUser, client.Options{Scheme: admin.Scheme()})
	must(t, err)
	ctx := t.Context()
	must(t, authz.AddToScheme(admin.Scheme()))
	const group = "external-nat.clemon.icu"
	for _, a := range []authz.ResourceAttributes{
		{Namespace: "other", Resource: "secrets", Verb: "list"},
		{Namespace: "other", Resource: "configmaps", Verb: "get"},
		{Namespace: "default", Resource: "configmaps", Name: PolicyName, Verb: "update"},
		{Namespace: "default", Group: "coordination.k8s.io", Resource: "leases", Name: "other", Verb: "delete"},
		{Namespace: "other", Group: group, Resource: "natmappings", Verb: "create"},
		{Group: group, Resource: "natgatewayactions", Verb: "update"},
		{Group: group, Resource: "natgateways", Verb: "delete"},
		{Group: "incus-lb.clemon.icu", Resource: "vipreservationclaims", Verb: "get"},
	} {
		review := &authz.SubjectAccessReview{Spec: authz.SubjectAccessReviewSpec{User: fixtureController, ResourceAttributes: &a}}
		must(t, admin.Create(ctx, review))
		if review.Status.Allowed || review.Status.EvaluationError != "" {
			t.Fatalf("unexpected authorization for %+v: %+v", a, review.Status)
		}
	}
	port := intstr.FromInt(443)
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: "default", Name: "app"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
	eventually(t, "controller RBAC", func() bool { return user.Create(ctx, app.DeepCopy(), client.DryRunAll) == nil })
	must(t, admin.Create(ctx, app))
	// Leave the endpoint down: ordinary requests must fail closed, while the
	// controller's exact finalizer delta and the status subresource still work.
	must(t, opts.Install(cfg))
	denied := func(c client.Client, x *api.NATMapping) bool {
		return apierrors.IsInternalError(c.Update(ctx, x, client.DryRunAll))
	}
	mark := app.DeepCopy()
	mark.Finalizers = []string{finalizer}
	eventually(t, "forged controller marker", func() bool { return denied(admin, mark.DeepCopy()) })
	for i, change := range []func(*api.NATMapping){
		func(m *api.NATMapping) { m.Spec.Mappings[0].ExternalPorts.IntVal = 8443 },
		func(m *api.NATMapping) { m.Finalizers = append(m.Finalizers, "example.org/extra") },
		func(m *api.NATMapping) { m.Labels = map[string]string{"x": "y"} },
		func(m *api.NATMapping) { m.GenerateName = "other-" },
		func(m *api.NATMapping) { m.Annotations = map[string]string{termKey: "spoof"} },
		func(m *api.NATMapping) {
			m.OwnerReferences = []meta.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: "web", UID: "1"}}
		},
	} {
		x := mark.DeepCopy()
		change(x)
		if err := user.Update(ctx, x, client.DryRunAll); !apierrors.IsInternalError(err) {
			t.Fatalf("change %d: %v", i, err)
		}
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(mark)
	must(t, err)
	extra := &unstructured.Unstructured{Object: raw}
	extra.SetGroupVersionKind(api.GroupVersion.WithKind("NATMapping"))
	must(t, unstructured.SetNestedField(raw, "other", "spec", "unexpected"))
	if err := user.Update(ctx, extra, client.DryRunAll, client.FieldValidation("Ignore")); !apierrors.IsInternalError(err) {
		t.Fatalf("preserved field: %v", err)
	}
	must(t, user.Update(ctx, mark))
	must(t, user.Status().Update(ctx, mark))
	must(t, admin.Delete(ctx, mark))
	must(t, user.Get(ctx, client.ObjectKeyFromObject(mark), mark))
	if mark.DeletionTimestamp == nil {
		t.Fatal("deletion lost finalizer")
	}
	mark.Finalizers = nil
	run, cancel := context.WithCancel(ctx)
	w.Register("/validate", &admission.Webhook{Handler: check.Hook{Controller: fixtureController, Reader: user}})
	done := make(chan error, 1)
	go func() { done <- w.Start(run) }()
	defer func() { cancel(); must(t, <-done) }()
	eventually(t, "rendered URL and CA", func() bool { return probeAdmission(ctx, user, "default") == nil })
	if err := admin.Update(ctx, mark.DeepCopy(), client.DryRunAll); !apierrors.IsForbidden(err) {
		t.Fatalf("forged removal: %v", err)
	}
	must(t, user.Update(ctx, mark))
}

func (objects chartObjects) find(t *testing.T, kind, name string) *unstructured.Unstructured {
	t.Helper()
	for _, o := range objects {
		if o.GetKind() == kind && o.GetName() == name {
			return o
		}
	}
	t.Fatalf("missing %s %s", kind, name)
	return nil
}

func TestRegistrationRendering(t *testing.T) {
	defaults := renderRegistration(t, "--set-string", "gateway=edge")
	numeric := renderRegistration(t, "--set-string", "gateway=edge", "--namespace", "123")
	if numeric.find(t, "Service", "external-nat-webhook").GetNamespace() != "123" {
		t.Fatal("namespace must remain a string")
	}
	defaults.find(t, "ServiceAccount", "external-nat-controller")
	svc := defaults.find(t, "Service", "external-nat-webhook")
	if publish, _, _ := unstructured.NestedBool(svc.Object, "spec", "publishNotReadyAddresses"); !publish {
		t.Fatal("webhook Service depends on readiness")
	}
	cert := defaults.find(t, "Certificate", "external-nat-webhook-tls")
	if dns, _, _ := unstructured.NestedStringSlice(cert.Object, "spec", "dnsNames"); len(dns) != 1 || dns[0] != "external-nat-webhook.default.svc" {
		t.Fatal("incorrect Service DNS")
	}
	hook := defaults.find(t, "ValidatingWebhookConfiguration", "external-nat-webhook")
	var cfg registration.ValidatingWebhookConfiguration
	must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(hook.Object, &cfg))
	ref := cfg.Webhooks[0].ClientConfig.Service
	if ref == nil || ref.Name != svc.GetName() || ref.Namespace != svc.GetNamespace() || *ref.Path != "/validate" || cfg.Annotations["cert-manager.io/inject-ca-from"] != "default/"+cert.GetName() {
		t.Fatal("Service or CA mismatch")
	}
	vm := renderRegistration(t, "--set", "controllerUser=nat-vm,webhook.url=https://nat.example.org:9443")
	cert = vm.find(t, "Certificate", "external-nat-webhook-tls")
	if dns, _, _ := unstructured.NestedStringSlice(cert.Object, "spec", "dnsNames"); len(dns) != 1 || dns[0] != "nat.example.org" {
		t.Fatal("incorrect VM SAN")
	}
	vm = renderRegistration(t, "--set", "controllerUser=nat-vm,webhook.url=https://[2001:db8::1]:9443")
	cert = vm.find(t, "Certificate", "external-nat-webhook-tls")
	if ips, _, _ := unstructured.NestedStringSlice(cert.Object, "spec", "ipAddresses"); len(ips) != 1 || ips[0] != "2001:db8::1" {
		t.Fatal("incorrect VM IPv6 SAN")
	}
	for _, flags := range []string{
		"", "gateway=*", "gateway=edge,replicaCount=0", "gateway=edge,replicaCount=3",
		"gateway=edge,controllerUser=nat-vm",
		"gateway=edge,controllerUser=nat-vm,webhook.url=https://nat.example.org",
		"gateway=edge,policy.defaultFamilies[0]=IPv4",
		"webhook.url=https://nat.example.org,controllerUser=system:serviceaccount:nat-:agent,claimAccess=true",
		"webhook.url=https://nat.example.org,controllerUser=system:serviceaccount:nat:bad..name,claimAccess=true",
		"webhook.url=https://nat.example.org,controllerUser=nat-vm,claimAccess=true",
		"webhook.url=https://nat.example.org",
		"controllerUser=nat-vm,webhook.url=http://nat.example.org",
		"controllerUser=nat-vm,webhook.url=https://bad..host:9443",
		"controllerUser=nat-vm,webhook.url=https://-bad.example",
		"controllerUser=nat-vm,webhook.url=https://192.0.2.256",
		"controllerUser=nat-vm,webhook.url=https://[dead]",
		"controllerUser=nat-vm,webhook.url=https://[1::2::3]",
		"controllerUser=nat-vm,webhook.url=https://nat.example.org:0",
		"controllerUser=nat-vm,webhook.url=https://nat.example.org:65536",
		"gateway=edge,webhook.certManager.enabled=false",
		"gateway=edge,webhook.caBundle=untrusted",
		"gateway=edge,webhook.certManager.enabled=false,webhook.caBundle=invalid",
	} {
		args := []string{"template", "nat", "../../charts/external-nat-controller"}
		if flags != "" {
			args = append(args, "--set", flags)
		}
		if err := exec.CommandContext(t.Context(), "helm", args...).Run(); err == nil {
			t.Errorf("accepted invalid options %q", flags)
		}
	}
}
