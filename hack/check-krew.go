//go:build ignore

// Verify the generated manifest against the actual CLI archives.
package main

import (
	"crypto/sha256"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v2"
)

func main() {
	tag, dir := os.Args[1], os.Args[2]
	var plugin struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string
		Metadata   struct{ Name string }
		Spec       struct {
			Version, Homepage string
			Description       string `yaml:"shortDescription"`
			Platforms         []struct {
				Selector struct {
					Labels struct{ OS, Arch string } `yaml:"matchLabels"`
				}
				URI, SHA256, Bin string
			}
		}
	}
	if err := yaml.UnmarshalStrict(read(dir, "ext-nat.yaml"), &plugin); err != nil {
		log.Fatal(err)
	}
	if plugin.APIVersion != "krew.googlecontainertools.github.com/v1alpha2" || plugin.Kind != "Plugin" ||
		plugin.Metadata.Name != "ext-nat" || plugin.Spec.Version != tag {
		log.Fatal("unexpected Krew plugin metadata")
	}
	want := map[string]bool{"linux-amd64": true, "linux-arm64": true, "darwin-amd64": true, "darwin-arm64": true}
	for _, p := range plugin.Spec.Platforms {
		labels := p.Selector.Labels
		platform := labels.OS + "-" + labels.Arch
		if !want[platform] {
			log.Fatalf("unexpected or duplicate platform %q", platform)
		}
		delete(want, platform)
		name := "kubectl-ext_nat-" + platform + ".tar.gz"
		url := "https://github.com/c1emon/external-nat-controller/releases/download/" + tag + "/" + name
		if p.Bin != "kubectl-ext_nat" || p.URI != url || p.SHA256 != fmt.Sprintf("%x", sha256.Sum256(read(dir, name))) {
			log.Fatalf("Krew entry does not match %s", name)
		}
	}
	if len(want) != 0 {
		log.Fatalf("missing Krew platforms: %v", want)
	}
}

func read(dir, name string) []byte {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		log.Fatal(err)
	}
	return data
}
