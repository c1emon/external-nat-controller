//go:build integration

package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	registration "k8s.io/api/admissionregistration/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func localAPI(t *testing.T) (*rest.Config, client.Client) {
	t.Helper()
	return localAPIAt(t, "")
}

func localAPIAt(t *testing.T, advertiseAddress string) (*rest.Config, client.Client) {
	t.Helper()
	local := false
	env := &envtest.Environment{UseExistingCluster: &local, CRDDirectoryPaths: []string{"../../charts/external-nat-controller/crds"}, ErrorIfCRDPathMissing: true}
	if advertiseAddress != "" {
		env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", advertiseAddress)
	}
	cfg, e := env.Start()
	if e != nil && env.Config != nil {
		_ = env.Stop()
	}
	must(t, e)
	t.Cleanup(func() { must(t, env.Stop()) })
	m, e := NewManager(cfg, "default", "0", nil)
	must(t, e)
	c, e := client.New(cfg, client.Options{Scheme: m.GetScheme()})
	must(t, e)
	return cfg, c
}

func eventually(t *testing.T, label string, fn func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); {
		if fn() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal(label)
}

func install(t *testing.T, opts *envtest.WebhookInstallOptions) webhook.Server {
	t.Helper()
	fail, none, path := registration.Fail, registration.SideEffectClassNone, "/validate"
	opts.LocalServingHost = "127.0.0.1"
	opts.ValidatingWebhooks = []*registration.ValidatingWebhookConfiguration{{ObjectMeta: meta.ObjectMeta{Name: "nat"}, Webhooks: []registration.ValidatingWebhook{{
		Name: "validate.external-nat.clemon.icu", AdmissionReviewVersions: []string{"v1"}, FailurePolicy: &fail, SideEffects: &none,
		MatchConditions: []registration.MatchCondition{{Name: "controller-finalizer", Expression: `!(request.operation == "UPDATE" && request.userInfo.username == "admin" && object.spec == oldObject.spec && has(object.metadata.annotations) == has(oldObject.metadata.annotations) && (!has(object.metadata.annotations) || object.metadata.annotations == oldObject.metadata.annotations) && has(object.metadata.labels) == has(oldObject.metadata.labels) && (!has(object.metadata.labels) || object.metadata.labels == oldObject.metadata.labels) && has(object.metadata.ownerReferences) == has(oldObject.metadata.ownerReferences) && (!has(object.metadata.ownerReferences) || object.metadata.ownerReferences == oldObject.metadata.ownerReferences) && (has(object.metadata.finalizers) ? object.metadata.finalizers : []) != (has(oldObject.metadata.finalizers) ? oldObject.metadata.finalizers : []) && (has(object.metadata.finalizers) ? object.metadata.finalizers : []).filter(x,x != "external-nat.clemon.icu/protection") == (has(oldObject.metadata.finalizers) ? oldObject.metadata.finalizers : []).filter(x,x != "external-nat.clemon.icu/protection"))`}},
		ClientConfig:    registration.WebhookClientConfig{Service: &registration.ServiceReference{Path: &path, Name: "test", Namespace: "default"}},
		Rules:           []registration.RuleWithOperations{{Operations: []registration.OperationType{registration.Create, registration.Update, registration.Delete}, Rule: registration.Rule{APIGroups: []string{api.GroupVersion.Group}, APIVersions: []string{"v1alpha1"}, Resources: []string{"*"}}}},
	}}}}
	must(t, opts.PrepWithoutInstalling())
	t.Cleanup(func() { must(t, opts.Cleanup()) })
	return webhook.NewServer(webhook.Options{Host: opts.LocalServingHost, Port: opts.LocalServingPort, CertDir: opts.LocalServingCertDir})
}

type failedWrite struct {
	client.Writer
	lost bool
}

func (w failedWrite) Update(ctx context.Context, o client.Object, opts ...client.UpdateOption) error {
	if w.lost {
		if e := w.Writer.Update(ctx, o, opts...); e != nil {
			return e
		}
	}
	return errors.New("timeout")
}
