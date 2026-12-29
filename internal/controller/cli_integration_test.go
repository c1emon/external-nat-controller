//go:build integration

package controller

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	rbac "k8s.io/api/rbac/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/clientcmd"
	config "k8s.io/client-go/tools/clientcmd/api"
)

// The plugin imports controller projections. Run the actual binary to exercise
// kubeconfig loading, RBAC, stdout/stderr separation and process termination.
func TestCLIActionAfterTimeout(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "kubectl-ext_nat")
	must(t, exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../cmd/kubectl-ext_nat").Run())
	cfg, c := localAPIAt(t, "", true)
	must(t, rbac.AddToScheme(c.Scheme()))
	ctx := t.Context()
	g := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "edge"}, Spec: api.NATGatewaySpec{Host: "edge.test", Provider: "OPNsense", Interface: "wan", CredentialsRef: "not-for-display"}}
	must(t, c.Create(ctx, g))
	identity(g)
	must(t, c.Status().Update(ctx, g))
	id := g.Status.FreezeControls[0].ConfirmationID
	run := func(user string, success bool, args ...string) (string, string) {
		t.Helper()
		// The ephemeral envtest credentials travel only through a pipe.
		k := config.NewConfig()
		k.CurrentContext = "isolated"
		k.Clusters["test"] = &config.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
		k.Contexts["isolated"] = &config.Context{Cluster: "test", AuthInfo: "caller"}
		k.AuthInfos["caller"] = &config.AuthInfo{ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData, Impersonate: user}
		data, err := clientcmd.Write(*k)
		must(t, err)
		cmd := exec.CommandContext(ctx, bin, append(args, "--kubeconfig=/dev/stdin", "-o=json")...)
		var stderr bytes.Buffer
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if (err == nil) != success || bytes.Contains(out, []byte("not-for-display")) || strings.Contains(stderr.String(), "not-for-display") {
			t.Fatal("unexpected CLI exit or disclosure", err)
		}
		return string(out), stderr.String()
	}
	// A tenant can read one mapping without gateway, journal or Claim access.
	port := intstr.FromInt(443)
	m := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default", Annotations: map[string]string{"private": "not-for-display"}}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "svc"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
	must(t, c.Create(ctx, m))
	role := meta.ObjectMeta{Name: "read-web", Namespace: "default"}
	must(t, c.Create(ctx, &rbac.Role{ObjectMeta: role, Rules: []rbac.PolicyRule{{APIGroups: []string{api.GroupVersion.Group}, Resources: []string{"natmappings"}, ResourceNames: []string{"web"}, Verbs: []string{"get"}}}}))
	must(t, c.Create(ctx, &rbac.RoleBinding{ObjectMeta: role, RoleRef: rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "Role", Name: role.Name}, Subjects: []rbac.Subject{{Kind: "User", Name: "viewer", APIGroup: rbac.GroupName}}}))
	mapping, _ := run("viewer", true, "mapping", "describe", "web")
	if !strings.Contains(mapping, "default/svc") {
		t.Fatal("missing namespaced mapping")
	}
	_, claimDenied := run("viewer", false, "claim", "list")
	if !strings.Contains(claimDenied, "权限") {
		t.Fatal("expected Claim permission rejection")
	}
	args := []string{"gateway", "freeze", "edge", "--yes", "--confirmation-id", id, "--timeout=50ms"}
	_, denied := run("viewer", false, args...)
	if !strings.Contains(denied, "权限") {
		t.Fatal("missing permission diagnostic")
	}
	stale := slices.Clone(args)
	stale[5] = "obsolete"
	_, rejected := run("", false, stale...)
	if !strings.Contains(rejected, "确认 ID") {
		t.Fatal("expected stale confirmation rejection")
	}
	var actions api.NATGatewayActionList
	must(t, c.List(ctx, &actions))
	if len(actions.Items) != 0 {
		t.Fatal("unauthorized or stale submission")
	}
	_, trace := run("", false, args...)
	must(t, c.List(ctx, &actions))
	if len(actions.Items) != 1 {
		t.Fatal("expected one submitted action")
	}
	a := &actions.Items[0]
	if a.Spec.Action != "Freeze" || string(a.Spec.ConfirmationID) != id || !strings.Contains(trace, "action describe "+a.Name) {
		t.Fatal("missing trace or incorrect action")
	}
	// No process remains to wait for the action. Complete the real transition.
	e := &Engine{Store: &Store{Reader: c, Writer: c}, Client: c}
	must(t, e.action(ctx, g, a, true))
	if !slices.Contains(g.Status.Frozen, "*") {
		t.Fatal("gateway not frozen")
	}
	out, _ := run("", true, "action", "describe", a.Name)
	var result struct{ Name, Result string }
	must(t, json.Unmarshal([]byte(out), &result))
	if result.Name != a.Name || result.Result != "Succeeded" {
		t.Fatal("did not recover original action result")
	}
}
