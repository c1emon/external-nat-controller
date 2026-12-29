//go:build integration

package controller

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestInstallRenderFailure(t *testing.T) {
	out := t.TempDir()
	files := []string{"crds.yaml", "resources.yaml", "install.yaml"}
	for _, name := range files {
		must(t, os.WriteFile(filepath.Join(out, name), []byte(name), 0600))
	}
	cmd := exec.CommandContext(t.Context(), "make", "manifests", "VALUES=charts/external-nat-controller/values.yaml", "MANIFEST_DIR="+out)
	cmd.Dir = "../.."
	if data, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(data, []byte("gateway must explicitly name")) {
		t.Fatal("expected missing gateway to stop rendering")
	}
	entries, err := os.ReadDir(out)
	must(t, err)
	if len(entries) != len(files) {
		t.Fatal("failed render left temporary files")
	}
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(out, name))
		must(t, err)
		if string(data) != name {
			t.Fatalf("failed render replaced %s", name)
		}
	}
}

// The split files allow an operator to wait for CRD establishment. The
// combined bundle must describe the same objects as a single Helm render.
func TestInstallManifests(t *testing.T) {
	for _, mode := range []string{"cluster", "vm"} {
		t.Run(mode, func(t *testing.T) {
			out := t.TempDir()
			values := "config/examples/" + mode + "-values.yaml"
			command := func(name string, args ...string) []byte {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), name, args...)
				cmd.Dir = "../.."
				data, err := cmd.Output()
				if e, ok := err.(*exec.ExitError); ok {
					t.Fatalf("%s: %.500s", name, e.Stderr)
				}
				must(t, err)
				return data
			}
			command("make", "manifests", "VALUES="+values, "MANIFEST_DIR="+out, "NAT_NAMESPACE=external-nat-system")
			read := func(file string) chartObjects {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(out, file))
				must(t, err)
				return decodeChart(t, data)
			}
			crds := read("crds.yaml")
			var names []string
			for _, o := range crds {
				if o.GetKind() != "CustomResourceDefinition" {
					t.Fatalf("unexpected %s in crds.yaml", o.GetKind())
				}
				names = append(names, o.GetName())
			}
			slices.Sort(names)
			if !slices.Equal(names, []string{"natgatewayactions.external-nat.clemon.icu", "natgateways.external-nat.clemon.icu", "natmappings.external-nat.clemon.icu"}) {
				t.Fatalf("unexpected CRDs: %v", names)
			}
			want := decodeChart(t, command("helm", "template", "external-nat", "charts/external-nat-controller", "-n", "external-nat-system", "--include-crds", "-f", values))
			install := read("install.yaml")
			if !reflect.DeepEqual(install, want) || !reflect.DeepEqual(install, append(crds, read("resources.yaml")...)) {
				t.Fatal("split or combined manifests differ from the chart")
			}
		})
	}
}
