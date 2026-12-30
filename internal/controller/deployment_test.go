//go:build integration

package controller

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func rejectChart(t *testing.T, flags string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "helm", "template", "nat", "../../charts/external-nat-controller", "--set", flags)
	if err := cmd.Run(); err == nil {
		t.Errorf("accepted invalid values %s", flags)
	}
}

func TestServiceAccountWithoutSchema(t *testing.T) {
	for _, tc := range []struct{ flag, want string }{
		{"--set=serviceAccount=false", "serviceAccount must be an object"},
		{"--set-string=serviceAccount.create=false", "serviceAccount.create must be a boolean"},
		{"--set=serviceAccount.name=false", "serviceAccount.name must be a string"},
	} {
		cmd := exec.CommandContext(t.Context(), "helm", "template", "nat", "../../charts/external-nat-controller",
			"--skip-schema-validation", "--set", "gateway=edge", tc.flag)
		if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), tc.want) {
			t.Errorf("expected %q for %s", tc.want, tc.flag)
		}
	}
}

func TestDeploymentRendering(t *testing.T) {
	render := func(args ...string) apps.DeploymentSpec {
		t.Helper()
		objs := renderRelease(t, "external-nat", append([]string{"--set", "gateway=edge"}, args...)...)
		var d apps.Deployment
		must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objs.find(t, "Deployment", "external-nat-controller").Object, &d))
		return d.Spec
	}
	d := render("--is-upgrade")
	pref := d.Template.Spec.Affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	if len(pref) != 1 || pref[0].PodAffinityTerm.TopologyKey != "kubernetes.io/hostname" || !maps.Equal(pref[0].PodAffinityTerm.LabelSelector.MatchLabels, d.Selector.MatchLabels) || d.Strategy.Type != "" {
		t.Fatal("unexpected default spread or strategy")
	}
	if render("--set", "replicaCount=1").Template.Spec.Affinity != nil || render("--set-json", "affinity={}").Template.Spec.Affinity != nil {
		t.Fatal("unexpected anti-affinity")
	}
	const twoNode = "../../config/examples/two-node-values.yaml"
	d = render("-f", twoNode, "--set", "nodeSelector.pool=infra,tolerations[0].operator=Exists,resources.requests.cpu=50m,topologySpreadConstraints[0].maxSkew=1,topologySpreadConstraints[0].topologyKey=zone,topologySpreadConstraints[0].whenUnsatisfiable=ScheduleAnyway")
	pod := d.Template.Spec
	anti := pod.Affinity.PodAntiAffinity
	roll := d.Strategy.RollingUpdate
	if len(anti.PreferredDuringSchedulingIgnoredDuringExecution) != 0 || len(anti.RequiredDuringSchedulingIgnoredDuringExecution) != 1 || d.Strategy.Type != "RollingUpdate" || roll.MaxSurge.IntValue() != 0 || roll.MaxUnavailable.IntValue() != 1 {
		t.Fatal("invalid two-node update")
	}
	hard := anti.RequiredDuringSchedulingIgnoredDuringExecution[0]
	if hard.TopologyKey != "kubernetes.io/hostname" || !maps.Equal(hard.LabelSelector.MatchLabels, d.Template.Labels) {
		t.Fatal("two-node example does not target this release")
	}
	if pod.NodeSelector["pool"] != "infra" || pod.Tolerations[0].Operator != "Exists" || pod.TopologySpreadConstraints[0].MaxSkew != 1 || pod.Containers[0].Resources.Requests.Cpu().MilliValue() != 50 {
		t.Fatal("missing pod options")
	}
	overlay := filepath.Join(t.TempDir(), "override.yaml")
	layered := func(value string) *core.Affinity {
		t.Helper()
		must(t, os.WriteFile(overlay, []byte("affinity: "+value+"\n"), 0600))
		return render("-f", twoNode, "-f", overlay).Template.Spec.Affinity
	}
	if a := layered("{}"); a == nil || a.PodAntiAffinity == nil || len(a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution) != 1 {
		t.Fatal("empty map should preserve previously merged hard anti-affinity")
	}
	if a := layered("null"); a == nil || a.PodAntiAffinity == nil || len(a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution) != 0 || len(a.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution) != 1 {
		t.Fatal("null should restore the two-replica default preference")
	}
	if a := layered("{podAntiAffinity: null}"); a != nil && a.PodAntiAffinity != nil {
		t.Fatal("explicit null should clear the earlier podAntiAffinity rule")
	}
	must(t, os.WriteFile(overlay, []byte("strategy: {type: Recreate, rollingUpdate: null}\n"), 0600))
	for _, extra := range [][]string{nil, {"--skip-schema-validation"}} {
		args := append([]string{"--is-upgrade", "-f", twoNode, "-f", overlay}, extra...)
		strategy := render(args...).Strategy
		if strategy.Type != apps.RecreateDeploymentStrategyType || strategy.RollingUpdate != nil {
			t.Fatalf("explicit null did not clear rollingUpdate: %+v", strategy)
		}
	}
	must(t, os.WriteFile(overlay, []byte("strategy: {type: Recreate}\n"), 0600))
	cmd := exec.CommandContext(t.Context(), "helm", "template", "external-nat", "../../charts/external-nat-controller",
		"--set", "gateway=edge", "-f", twoNode, "-f", overlay)
	if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), "strategy.rollingUpdate conflicts with Recreate") {
		t.Fatal("expected inherited rollingUpdate to conflict with Recreate")
	}
	for _, flags := range []string{"strategy.type=Recreate,strategy.rollingUpdate.maxSurge=1", "strategy.rollingUpdate.maxSurge=0,strategy.rollingUpdate.maxUnavailable=00%", "tolerations=invalid", "nodeSelector.pool=true"} {
		rejectChart(t, "gateway=edge,"+flags)
	}
}
