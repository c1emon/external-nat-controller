package cli

import (
	"context"
	"io"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/controller"
	"external-nat.clemon.icu/controller/internal/mapping"

	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Read each source directly. Store.Read deliberately tolerates missing policy
// during cleanup, but a diagnostic must propagate failures without partial data.
func queryClaimStatus(ctx context.Context, c client.Reader, o options, out io.Writer) error {
	var src, snap core.ConfigMap
	for _, target := range []struct {
		name string
		cm   *core.ConfigMap
	}{{controller.PolicyName, &src}, {controller.SnapshotName, &snap}} {
		if err := c.Get(ctx, client.ObjectKey{Namespace: o.controllerNamespace, Name: target.name}, target.cm); err != nil {
			return err
		}
		if target.cm.DeletionTimestamp != nil || target.cm.UID == "" || target.cm.ResourceVersion == "" {
			return problem("策略或快照正在删除或缺少版本信息")
		}
	}
	const file = "policy.yaml"
	p := mapping.ParsePolicy(src.Data[file])
	if p == nil {
		return problem("当前策略无效")
	}
	marker := snap.Data["claimRequester"]
	binding := "mismatch"
	switch {
	case marker == "none":
		binding = "none"
	case !claim.ValidRequester(marker):
		return problem("快照 claimRequester 缺失或无效")
	case marker == o.requester:
		binding = "matched"
	}

	// Only the single-key installation seed may lack a committed policy.
	var cooperative any
	synced := false
	if len(snap.Data) != 1 {
		saved := mapping.ParsePolicy(snap.Data[file])
		if saved == nil || snap.Data["source"] == "" || saved.Cooperative() && binding == "none" {
			return problem("策略快照不完整或绑定与协作策略冲突")
		}
		cooperative = saved.Cooperative()
		synced = snap.Data["source"] == string(src.UID)+"/"+src.ResourceVersion && src.Data[file] == snap.Data[file]
	}
	var claims claim.VIPReservationClaimList
	if err := c.List(ctx, &claims); err != nil {
		return err
	}
	blocking := 0
	for i := range claims.Items {
		if claim.BlocksDrain(&claims.Items[i], o.requester) {
			blocking++
		}
	}
	var gateways api.NATGatewayList
	if err := c.List(ctx, &gateways); err != nil {
		return err
	}
	var stale, blocked, pending, unsafe int
	for i := range gateways.Items {
		g := &gateways.Items[i]
		if !gatewayCurrent(g) {
			stale++
		}
		if g.Status.ClaimDrainBlocked {
			blocked++
		}
		if g.Status.PendingRound != "" {
			pending++
		}
		unsafe += len(g.Status.UnsafeEndpoints)
	}
	row := view{
		"policySynced": synced, "policyCooperative": p.Cooperative(), "snapshotCooperative": cooperative,
		"claimRequester": binding, "liveBlockingClaims": blocking,
		"gatewayCount": len(gateways.Items), "staleGateways": stale, "claimDrainBlockedGateways": blocked,
		"pendingRoundGateways": pending, "unsafeEndpointCount": unsafe,
		"advice": "策略、快照、实时 Claim 和网关状态分别读取，未核验内部清理记录。none 也可能是初始值，不能据此撤权。",
	}
	if binding == "mismatch" {
		row["liveBlockingClaims"] = nil
		row["advice"] = "指定身份与快照不符，无法确认阻塞数量，请核对 --requester。不能据此撤权。"
	}
	return renderViews(out, o.output, "", []view{row}, true)
}
