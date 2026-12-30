package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/controller"

	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

func TestClaimStatusOptions(t *testing.T) {
	for _, args := range []string{"gateway status", "action status foo", "claim status name", "claim status --entry x", "claim status -A", "claim status --yes", "claim status --controller-namespace BAD", "claim list --controller-namespace ns", "claim status --requester invalid"} {
		if _, err := parse(strings.Fields(args)); err == nil {
			t.Fatal(args)
		}
	}
	o, err := parse(strings.Fields("claim status --controller-namespace ns"))
	if err != nil || !o.readOnly() || o.requester != "system:serviceaccount:ns:external-nat-controller" {
		t.Fatal("invalid namespace default")
	}
}

func claimStatusFixture(t *testing.T) (options, *core.ConfigMap, *core.ConfigMap) {
	t.Helper()
	o, err := parse(strings.Fields("claim status --controller-namespace ns --requester system:serviceaccount:ns:hidden -ojson"))
	if err != nil || o.requester != "system:serviceaccount:ns:hidden" {
		t.Fatal("requester override")
	}
	const policy = "defaultFamilies: [IPv4]\nvipReservation: {default: Independent, byClass: {incus-lb.clemon.icu/ovn: Cooperative}}"
	src := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: "ns", Name: controller.PolicyName, UID: "hidden", ResourceVersion: "2"}, Data: map[string]string{"policy.yaml": policy}}
	snap := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: "ns", Name: controller.SnapshotName, UID: "snap", ResourceVersion: "3"}, Data: map[string]string{"source": "hidden/2", "policy.yaml": policy, "claimRequester": o.requester}}
	return o, src, snap
}

func TestClaimStatus(t *testing.T) {
	o, src, snap := claimStatusFixture(t)
	g := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "hidden"}, Status: api.NATGatewayStatus{ClaimDrainBlocked: true, PendingRound: "hidden", UnsafeEndpoints: []string{"hidden", "hidden"}}}
	x := func(name, requester string) client.Object {
		return &claim.VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: claim.VIPReservationClaimSpec{Requester: requester}}
	}
	read := func() view {
		t.Helper()
		got := queryFixture(t, o, src, snap, g, x("ext-nat-hidden", "other"), x("hidden", o.requester), x("ext-nat-both", o.requester), x("unrelated", "other"))
		if !strings.Contains(got, "不能据此撤权") {
			t.Fatal(got)
		}
		var row view
		if o.output != "table" {
			if err := yaml.Unmarshal([]byte(got), &row); err != nil {
				t.Fatal(err)
			}
		}
		return row
	}
	row := read()
	if row["policySynced"] != true || row["policyCooperative"] != true || row["snapshotCooperative"] != true || row["claimRequester"] != "matched" || row["liveBlockingClaims"] != float64(3) || row["unsafeEndpointCount"] != float64(2) || row["pendingRoundGateways"] != float64(1) || row["claimDrainBlockedGateways"] != float64(1) || row["staleGateways"] != float64(1) {
		t.Fatal(row)
	}
	o.output = "yaml"
	snap.Data["source"] = "hidden/1"
	if read()["policySynced"] != false {
		t.Fatal("ignored stale source")
	}
	snap.Data["source"] = "hidden/2"
	snap.Data["policy.yaml"] = "defaultFamilies: [IPv4]"
	snap.Data["claimRequester"] = o.requester + "-other"
	if row = read(); row["policySynced"] != false || row["snapshotCooperative"] != false || row["claimRequester"] != "mismatch" || row["liveBlockingClaims"] != nil {
		t.Fatal(row)
	}
	snap.Data["claimRequester"] = "none"
	src.Data["policy.yaml"] = snap.Data["policy.yaml"]
	if row = read(); row["policySynced"] != true || row["claimRequester"] != "none" || row["liveBlockingClaims"] != float64(3) {
		t.Fatal("none must not suppress live blockers")
	}
	snap.Data = map[string]string{"claimRequester": "none"}
	if row = read(); row["policySynced"] != false || row["snapshotCooperative"] != nil || row["claimRequester"] != "none" {
		t.Fatal(row)
	}
	o.output = "table"
	read()
}

type deniedStatusList struct {
	client.Reader
	denyGateways bool
}

func (r deniedStatusList) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	if _, ok := list.(*claim.VIPReservationClaimList); ok && r.denyGateways {
		return nil
	}
	return errors.New("hidden")
}

func TestClaimStatusFailsClosed(t *testing.T) {
	o, src, snap := claimStatusFixture(t)
	check := func(denyGateways bool) error {
		c := fake.NewClientBuilder().WithObjects(src, snap).Build()
		var b bytes.Buffer
		err := queryClaimStatus(t.Context(), deniedStatusList{c, denyGateways}, o, &b)
		if err == nil || b.Len() != 0 || strings.Contains(diagnostic(err).Error(), "hidden") {
			t.Fatal("unsafe failure")
		}
		return err
	}
	for _, denyGateways := range []bool{true, false} {
		if check(denyGateways).Error() != "hidden" {
			t.Fatal("list failure lost")
		}
	}
	for _, marker := range []string{"", "invalid", "none"} {
		snap.Data["claimRequester"] = marker
		if check(false).Error() == "hidden" {
			t.Fatal("invalid binding accepted")
		}
	}
}
