//go:build integration

package controller

import "testing"

func TestClaimDrainRisks(t *testing.T) {
	e, g, _ := emptyDeviceWithClaims(t, true)
	ctx := t.Context()
	if !e.claimsDrained(ctx, nil) {
		t.Fatal("empty deployment")
	}
	for _, key := range []string{"*", "vipr-obsolete", "ext-nat-631b71ced4ed8c9c028f48a8467be54f6abaad2f44da2755a7770c6e"} {
		g.Status.UnsafeEndpoints = []string{key}
		must(t, e.Client.Status().Update(ctx, g))
		if e.claimsDrained(ctx, nil) {
			t.Fatal("unbounded risk", key)
		}
	}
}
