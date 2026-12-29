package cli

import (
	"context"
	"fmt"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/journal"

	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func cleanupSelection(o options) ([]api.CleanupEntry, error) {
	if !o.yes {
		if len(o.incidents) != 0 || !validID(o.entry) || strings.Contains(o.entry, "=") {
			return nil, problem("交互清理确认须用 --entry 指定单个入口，不能指定 --incident-id")
		}
		return []api.CleanupEntry{{EntryID: api.ActionID(o.entry)}}, nil
	}
	if o.entry != "" || len(o.incidents) == 0 || len(o.incidents) > 256 {
		return nil, problem("使用 --yes 时仅接受 1 至 256 个 --incident-id 入口ID=异常ID")
	}
	var entries []api.CleanupEntry
	seen := map[string]bool{}
	for _, pair := range o.incidents {
		id, incident, ok := strings.Cut(pair, "=")
		if !ok || !validID(id) || !validID(incident) || strings.Contains(incident, "=") || seen[id] {
			return nil, problem("入口 ID 重复或 --incident-id 配对无效")
		}
		seen[id] = true
		entries = append(entries, api.CleanupEntry{EntryID: api.ActionID(id), IncidentID: api.ActionID(incident)})
	}
	return entries, nil
}

func (runner Runner) cleanupAction(ctx context.Context, c client.Client, o options) (api.NATGatewayActionSpec, string, error) {
	var zero api.NATGatewayActionSpec
	entries, err := cleanupSelection(o)
	if err != nil {
		return zero, "", err
	}
	var a api.NATMapping
	if err := c.Get(ctx, client.ObjectKey{Namespace: o.namespace, Name: o.name}, &a); err != nil {
		return zero, "", err
	}
	if a.Name != o.name || a.Namespace != o.namespace || a.UID == "" || a.Status.CompletedUID != "" ||
		a.Status.StartedUID != string(a.UID) || a.Status.StartBinding == "" || len(validation.IsDNS1123Subdomain(string(a.Spec.Gateway))) != 0 {
		return zero, "", problem("无法核实原申请身份或清理已完成")
	}
	var g api.NATGateway
	if err := c.Get(ctx, client.ObjectKey{Name: string(a.Spec.Gateway)}, &g); err != nil {
		return zero, "", err
	}
	if g.Name != string(a.Spec.Gateway) || g.UID == "" || g.Status.GatewayUID != string(g.UID) || g.Status.Isolation != nil || g.Status.PendingRound != "" {
		return zero, "", problem("网关身份不明或仍需完成隔离和未决操作核实")
	}
	public := map[api.ActionID]api.CleanupReview{}
	for _, r := range a.Status.CleanupReviews {
		if _, ok := public[r.EntryID]; ok {
			return zero, "", problem("公开清理记录包含重复入口")
		}
		public[r.EntryID] = r
	}
	stale := problem("清理入口不存在或异常已变化，请重新核实")
	required := map[api.ActionID]bool{}
	for _, e := range entries {
		r, ok := public[e.EntryID]
		if ok && o.yes && e.IncidentID != r.IncidentID {
			return zero, "", stale
		}
		if !ok || r.Address == "" {
			required[e.EntryID] = true
		}
	}
	var details map[api.ActionID]journal.RestrictedReview
	if len(required) > 0 {
		if runner.ReadCleanupReviews == nil {
			return zero, "", problem("受限清理记录读取不可用")
		}
		details, err = runner.ReadCleanupReviews(ctx, c, o.controllerNamespace, &a, &g, required)
		if err != nil {
			return zero, "", problem("无法核实受限清理记录，请检查控制器命名空间、映射 Secret 读取权限及原记录完整性")
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "确认旧映射已清理 %s/%s (UID %q) 网关 %s (UID %q)\n", a.Namespace, a.Name, a.UID, g.Name, g.UID)
	for i, e := range entries {
		r, visible := public[e.EntryID]
		if required[e.EntryID] {
			d, ok := details[e.EntryID]
			if !ok || visible && d.CleanupReview != r {
				return zero, "", stale
			}
			r = d.CleanupReview
			fmt.Fprintf(&b, "接口 %q %s %s %s 逻辑版本 %s 实际版本 %q 历史地址及版本 %q\n", d.Interface, d.Family, d.Mode, d.AddressType, d.Version, d.EndpointVersion, d.History)
		}
		if !validID(string(r.IncidentID)) || o.yes && e.IncidentID != r.IncidentID {
			return zero, "", stale
		}
		if !validCleanupTarget(r) {
			return zero, "", problem("旧入口地址、端口或协议无效")
		}
		entries[i] = r.CleanupEntry
		addr := r.Address
		if addr == "" {
			addr = "动态地址组（含空地址时的原生规则）"
		}
		fmt.Fprintf(&b, "入口 ID %s 异常 ID %s %s [%s]:%d → [%s]:%d\n", r.EntryID, r.IncidentID, r.Protocol, addr, r.Port, r.Target, r.TargetPort)
	}
	b.WriteString("请核实整条声明、运行规则、持久化配置及所有可恢复入口均已清理，未决提交、回滚及迟到写入的影响均已解除。")
	return api.NATGatewayActionSpec{Action: "ConfirmMappingCleanup", Gateway: a.Spec.Gateway, MappingRef: &api.ObjectReference{Namespace: api.Name(a.Namespace), Name: api.Name(a.Name), UID: api.Name(a.UID)}, Entries: entries}, b.String(), nil
}

func validCleanupTarget(r api.CleanupReview) bool {
	target := gateway.ParseAddress(r.Target)
	if !target.IsValid() || r.Protocol != "TCP" && r.Protocol != "UDP" || r.Port < 1 || r.Port > 65535 || r.TargetPort < 1 || r.TargetPort > 65535 {
		return false
	}
	if r.Address == "" {
		return true
	}
	return gateway.ParseAddress(r.Address).BitLen() == target.BitLen()
}
