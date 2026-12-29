//go:build integration

package controller

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	registration "k8s.io/api/admissionregistration/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	rbacclient "k8s.io/client-go/kubernetes/typed/rbac/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

const (
	fixtureController = "system:serviceaccount:external-nat-system:external-nat-controller"
	fixtureLBClass    = "incus-lb.clemon.icu/ovn"
)

func fixturePolicy(mode string) string {
	s := "defaultFamilies: [IPv4]\nvipReservation:\n  default: " + mode
	if mode == "Cooperative" {
		s += "\n  deployments:\n    - class: " + fixtureLBClass + "\n      allowedVIPCIDRs: [192.0.2.0/24]\n      watchNamespaces: [default]"
	}
	return s
}

func seedSnapshot(t *testing.T, c client.Client, claims bool) {
	t.Helper()
	user := "none"
	if claims {
		user = fixtureController
	}
	must(t, c.Create(t.Context(), &core.ConfigMap{
		ObjectMeta: meta.ObjectMeta{Namespace: "default", Name: SnapshotName},
		Data:       map[string]string{"claimRequester": user},
	}))
}

type claimProbe struct {
	http.RoundTripper
	requests *atomic.Int32
}

func (p claimProbe) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Path, "/apis/incus-lb.clemon.icu") {
		p.requests.Add(1)
	}
	return p.RoundTripper.RoundTrip(req)
}

// Run the manager as its actual requester. The admin client remains separate
// for fixture setup and the simulated LB's status writes.
func fixtureManagerConfig(t *testing.T, cfg *rest.Config, claims bool) *rest.Config {
	t.Helper()
	roles, err := rbacclient.NewForConfig(cfg)
	must(t, err)
	read := []string{"get", "list", "watch"}
	write := []string{"get", "list", "watch", "create", "update", "patch", "delete"}
	role := &rbac.ClusterRole{ObjectMeta: meta.ObjectMeta{Name: "test-external-nat"}, Rules: []rbac.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"services"}, Verbs: read},
		{APIGroups: []string{"events.k8s.io"}, Resources: []string{"events"}, Verbs: []string{"create", "patch"}},
		{APIGroups: []string{""}, Resources: []string{"secrets", "configmaps"}, Verbs: write},
		{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: write},
		{APIGroups: []string{api.GroupVersion.Group}, Resources: []string{"natgateways", "natgateways/status", "natmappings", "natmappings/status", "natgatewayactions", "natgatewayactions/status"}, Verbs: write},
	}}
	if claims {
		setup, err := client.New(cfg, client.Options{})
		must(t, err)
		installClaimManifest(t, setup, "../../config/examples/claim-consumer.yaml")
	}
	_, err = roles.ClusterRoles().Create(t.Context(), role, meta.CreateOptions{})
	must(t, err)
	_, err = roles.ClusterRoleBindings().Create(t.Context(), &rbac.ClusterRoleBinding{
		ObjectMeta: meta.ObjectMeta{Name: role.Name},
		RoleRef:    rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects:   []rbac.Subject{{Kind: "ServiceAccount", Namespace: "external-nat-system", Name: "external-nat-controller"}},
	}, meta.CreateOptions{})
	must(t, err)
	out := rest.CopyConfig(cfg)
	out.Impersonate.UserName = fixtureController
	if !claims {
		var requests atomic.Int32
		out.Wrap(func(rt http.RoundTripper) http.RoundTripper { return claimProbe{rt, &requests} })
		t.Cleanup(func() {
			if n := requests.Load(); n != 0 {
				t.Errorf("independent manager sent %d Claim API requests", n)
			}
		})
	}
	return out
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func localAPI(t *testing.T) (*rest.Config, client.Client) {
	t.Helper()
	return localAPIAt(t, "", false)
}

// Read the LB checkout directly. Never install a second copy of its CRD in the NAT chart.
func lbClaimsDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("LB_CLAIMS_DIR")
	if dir == "" {
		dir = "../../../incus-lb-controller/config/claims"
	}
	path := filepath.Join(dir, "crd", "claim.yaml")
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("missing LB Claim CRD at %s; set LB_CLAIMS_DIR to the matching config/claims directory", path)
	}
	return dir
}

func localAPIAt(t *testing.T, advertiseAddress string, claims bool) (*rest.Config, client.Client) {
	t.Helper()
	return fixtureAPI(t, advertiseAddress, claims, "")
}

func fixtureAPI(t *testing.T, advertiseAddress string, claims bool, serviceCIDRs string) (*rest.Config, client.Client) {
	t.Helper()
	local := false
	env := &envtest.Environment{UseExistingCluster: &local, CRDDirectoryPaths: []string{"../../charts/external-nat-controller/crds"}, ErrorIfCRDPathMissing: true}
	if serviceCIDRs != "" {
		env.ControlPlane.GetAPIServer().Configure().Set("service-cluster-ip-range", serviceCIDRs)
	}
	if claims {
		env.CRDDirectoryPaths = append(env.CRDDirectoryPaths, filepath.Join(lbClaimsDir(t), "crd"))
	}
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
	return installFor(t, opts, "admin")
}

func installFor(t *testing.T, opts *envtest.WebhookInstallOptions, user string) webhook.Server {
	t.Helper()
	fail, none, path := registration.Fail, registration.SideEffectClassNone, "/validate"
	opts.LocalServingHost = "127.0.0.1"
	opts.ValidatingWebhooks = []*registration.ValidatingWebhookConfiguration{{ObjectMeta: meta.ObjectMeta{Name: "nat"}, Webhooks: []registration.ValidatingWebhook{{
		Name: "validate.external-nat.clemon.icu", AdmissionReviewVersions: []string{"v1"}, FailurePolicy: &fail, SideEffects: &none,
		MatchConditions: []registration.MatchCondition{{Name: "controller-finalizer", Expression: `!(request.operation == "UPDATE" && request.userInfo.username == "` + user + `" && object.spec == oldObject.spec && has(object.metadata.annotations) == has(oldObject.metadata.annotations) && (!has(object.metadata.annotations) || object.metadata.annotations == oldObject.metadata.annotations) && has(object.metadata.labels) == has(oldObject.metadata.labels) && (!has(object.metadata.labels) || object.metadata.labels == oldObject.metadata.labels) && has(object.metadata.ownerReferences) == has(oldObject.metadata.ownerReferences) && (!has(object.metadata.ownerReferences) || object.metadata.ownerReferences == oldObject.metadata.ownerReferences) && (has(object.metadata.finalizers) ? object.metadata.finalizers : []) != (has(oldObject.metadata.finalizers) ? oldObject.metadata.finalizers : []) && (has(object.metadata.finalizers) ? object.metadata.finalizers : []).filter(x,x != "external-nat.clemon.icu/protection") == (has(oldObject.metadata.finalizers) ? oldObject.metadata.finalizers : []).filter(x,x != "external-nat.clemon.icu/protection"))`}},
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
