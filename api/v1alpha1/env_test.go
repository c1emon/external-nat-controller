//go:build integration

package v1alpha1

import (
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestLocalAPI(t *testing.T) {
	local := false
	env := &envtest.Environment{UseExistingCluster: &local}
	if _, err := env.Start(); err != nil {
		t.Fatal(err)
	}
	if err := env.Stop(); err != nil {
		t.Fatal(err)
	}
}
