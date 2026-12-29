//go:build integration

package controller

import (
	"bytes"
	"maps"
	"os/exec"
	"slices"
	"testing"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestMonitoringRendering(t *testing.T) {
	const name = "external-nat-metrics"
	const controller = "external-nat-controller"
	defaults := renderRegistration(t, "--set", "gateway=edge")
	var deploy apps.Deployment
	must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(defaults.find(t, "Deployment", controller).Object, &deploy))
	c := deploy.Spec.Template.Spec.Containers[0]
	if !slices.Contains(c.Args, "--metrics-address=:8080") || !slices.ContainsFunc(c.Ports, func(p core.ContainerPort) bool {
		return p.Name == "metrics" && p.ContainerPort == 8080
	}) {
		t.Fatal("missing metrics listener")
	}
	if c.LivenessProbe == nil || c.LivenessProbe.HTTPGet == nil || c.LivenessProbe.HTTPGet.Path != "/healthz" || c.LivenessProbe.HTTPGet.Port.IntVal != 8081 {
		t.Fatal("missing health probe")
	}
	var svc core.Service
	must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(defaults.find(t, "Service", name).Object, &svc))
	if svc.Spec.Type != core.ServiceTypeClusterIP || !maps.Equal(svc.Spec.Selector, deploy.Spec.Template.Labels) ||
		len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Name != "metrics" || svc.Spec.Ports[0].Port != 8080 || svc.Spec.Ports[0].TargetPort.StrVal != "metrics" {
		t.Fatal("expected dedicated internal metrics Service targeting controller pods")
	}
	on := renderRegistration(t, "--set", "gateway=edge,serviceMonitor.enabled=true")
	sm := on.find(t, "ServiceMonitor", name)
	selector, ok, err := unstructured.NestedStringMap(sm.Object, "spec", "selector", "matchLabels")
	must(t, err)
	if !ok || len(selector) == 0 || !maps.Equal(selector, svc.Labels) || sm.GetNamespace() != svc.Namespace || sm.GetAPIVersion() != "monitoring.coreos.com/v1" {
		t.Fatal("ServiceMonitor does not select metrics Service")
	}
	endpoints, _, err := unstructured.NestedSlice(sm.Object, "spec", "endpoints")
	must(t, err)
	if len(endpoints) != 1 {
		t.Fatalf("expected one ServiceMonitor endpoint, got %d", len(endpoints))
	}
	if endpoint, ok := endpoints[0].(map[string]any); !ok || endpoint["port"] != "metrics" || endpoint["path"] != "/metrics" {
		t.Fatal("incorrect ServiceMonitor endpoint")
	}

	off := renderRegistration(t, "--set", "gateway=edge,metrics.enabled=false")
	var disabled apps.Deployment
	must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(off.find(t, "Deployment", controller).Object, &disabled))
	c = disabled.Spec.Template.Spec.Containers[0]
	if !slices.Contains(c.Args, "--metrics-address=0") || slices.ContainsFunc(c.Ports, func(p core.ContainerPort) bool { return p.Name == "metrics" }) {
		t.Fatal("metrics listener still enabled")
	}
	vm := renderRegistration(t, "-f", "../../config/examples/vm-values.yaml")
	for mode, objects := range map[string]chartObjects{"default": defaults, "disabled": off, "vm": vm} {
		for _, o := range objects {
			if o.GetKind() == "ServiceMonitor" || (mode != "default" && o.GetKind() == "Service" && o.GetName() == name) {
				t.Fatalf("%s: unexpected %s %s", mode, o.GetKind(), o.GetName())
			}
		}
		var role rbac.ClusterRole
		must(t, runtime.DefaultUnstructuredConverter.FromUnstructured(objects.find(t, "ClusterRole", controller).Object, &role))
		if !slices.ContainsFunc(role.Rules, func(rule rbac.PolicyRule) bool {
			return slices.Equal(rule.APIGroups, []string{"events.k8s.io"}) && slices.Equal(rule.Resources, []string{"events"}) && slices.Equal(rule.Verbs, []string{"create", "patch"})
		}) {
			t.Fatalf("%s: missing events permission", mode)
		}
	}
}

func TestMonitoringInvalidCombinations(t *testing.T) {
	for _, settings := range []string{"gateway=edge,metrics.enabled=false", "controllerUser=vm,webhook.url=https://example.test"} {
		cmd := exec.CommandContext(t.Context(), "helm", "template", "nat", "../../charts/external-nat-controller", "--set", settings+",serviceMonitor.enabled=true")
		if data, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(data, []byte("serviceMonitor.enabled requires in-cluster metrics")) {
			t.Fatalf("expected rejection of ServiceMonitor with %s: %.500s", settings, data)
		}
	}
}
