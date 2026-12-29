package cli

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/controller"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func gatewayAction(ctx context.Context, c client.Client, o options) (api.NATGatewayActionSpec, string, error) {
	var g api.NATGateway
	var spec api.NATGatewayActionSpec
	if err := c.Get(ctx, client.ObjectKey{Name: o.name}, &g); err != nil {
		return spec, "", err
	}
	s := &g.Status
	if g.Generation < 1 || g.UID == "" || s.GatewayUID != string(g.UID) || s.ObservedGeneration != g.Generation || g.DeletionTimestamp != nil || s.Retiring || s.Retired || s.PendingAction != "" {
		return spec, "", problem("网关身份或状态尚未确认、正在删除或退役，或存在待写回操作，请先查询网关详情")
	}
	spec.Gateway = api.Name(g.Name)
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "网关 %q  UID %q  声明版本 %d\n", g.Name, g.UID, g.Generation)
	if o.verb == "confirm-capabilities" || o.verb == "retire" {
		host := strings.ToLower(strings.TrimSuffix(string(g.Spec.Host), "."))
		if ip, err := netip.ParseAddr(host); (err != nil || ip.Zone() != "") && len(validation.IsDNS1123Subdomain(host)) != 0 {
			return spec, "", problem("网关接入点无效")
		}
		fmt.Fprintf(&prompt, "管理接入点 %q\n", controller.Endpoint(g.Spec))
	}
	switch o.verb {
	case "confirm-capabilities":
		if s.DeviceRetiring {
			return spec, "", problem("设备正在退役，无法确认接入")
		}
		spec.Action = "ConfirmCapabilities"
		spec.ConfirmationID = api.ActionID(s.ConfirmationID)
		fmt.Fprintf(&prompt, "确认接入许可，兼容性 %q。请核实认证绑定、隔离、预留和实际转发路径。本操作不解除冻结、暂停或退避。", reasonCode(s.Compatibility))
	case "freeze", "unfreeze":
		detail, err := gatewayFreeze(&g, o, &spec)
		if err != nil {
			return spec, "", err
		}
		prompt.WriteString(detail)
	case "resume", "retire", "confirm-isolation":
		if o.confirmationID != "" || len(o.incidents) > 1 || o.yes && len(o.incidents) != 1 {
			return spec, "", problem("请用 --incident-id 指定一个当前事件，非交互模式必须同时指定 --yes")
		}
		id, detail, err := gatewayIncident(ctx, c, &g, o, &spec)
		if err != nil {
			return spec, "", err
		}
		if !validID(id) || len(o.incidents) == 1 && o.incidents[0] != id {
			return spec, "", problem("事件 ID 为空、类型不符或已过期")
		}
		spec.IncidentID = api.ActionID(id)
		prompt.WriteString(detail)
		return spec, prompt.String(), nil
	default:
		return spec, "", problem("未知网关操作")
	}
	if len(o.incidents) != 0 || !validID(string(spec.ConfirmationID)) || (o.yes || o.confirmationID != "") && o.confirmationID != string(spec.ConfirmationID) {
		return spec, "", problem("确认 ID 缺失或与当前操作范围不符，请重新查看网关详情")
	}
	fmt.Fprintf(&prompt, "\n确认 ID %q", spec.ConfirmationID)
	return spec, prompt.String(), nil
}

func gatewayFreeze(g *api.NATGateway, o options, spec *api.NATGatewayActionSpec) (string, error) {
	scope, label := "*", "整台网关"
	groupID := ""
	if o.group != "" {
		if o.firewall || len(validation.IsDNS1123Label(o.group)) != 0 {
			return "", problem("地址组名称无效或与 --firewall 冲突")
		}
		name := api.GroupName(o.group)
		if !slices.ContainsFunc(g.Spec.ExternalIPGroups, func(v api.ExternalIPGroup) bool { return v.Name == name }) {
			return "", problem("当前网关未声明该地址组")
		}
		for _, v := range g.Status.ExternalIPGroups {
			if v.Name == name {
				if groupID != "" || v.GroupID == "" {
					return "", problem("地址组身份不明确")
				}
				groupID = v.GroupID
			}
		}
		if groupID == "" {
			return "", problem("未确认地址组身份")
		}
		spec.Group = &name
		scope, label = o.group, fmt.Sprintf("DNAT 地址组 %q，组 ID %q", name, groupID)
	} else if o.firewall {
		spec.Firewall = &o.firewall
		scope, label = "Firewall", "Firewall IPv6 直连"
	}
	spec.Action = "Freeze"
	effect := "当前未冻结。冻结后阻止新增业务映射，已有授权和清理继续。"
	if o.verb == "unfreeze" {
		spec.Action = "Unfreeze"
		effect = "当前已冻结。解冻后重新计算新增映射，其他范围的冻结仍然有效。"
	}
	if slices.Contains(g.Status.Frozen, scope) != (spec.Action == "Unfreeze") {
		return "", problem("当前冻结状态与操作不符")
	}
	for _, v := range g.Status.FreezeControls {
		if v.Scope != scope {
			continue
		}
		if v.Action != spec.Action || v.GroupID != groupID || v.ConfirmationID == "" || spec.ConfirmationID != "" {
			return "", problem("冻结范围、身份或操作已变化")
		}
		spec.ConfirmationID = api.ActionID(v.ConfirmationID)
	}
	return label + "，" + effect, nil
}

func gatewayIncident(ctx context.Context, c client.Client, g *api.NATGateway, o options, spec *api.NATGatewayActionSpec) (string, string, error) {
	s := &g.Status
	if o.verb == "confirm-isolation" {
		v := s.Isolation
		if v == nil || v.ConfirmedBy != "" || v.Round == "" || v.Round != s.PendingRound || v.Term == "" || v.Term != s.RoundTerm || len(v.Operations) == 0 || slices.Contains(v.Operations, "") {
			return "", "", problem("当前没有范围完整且待确认的旧主隔离事件")
		}
		spec.Action = "ConfirmIsolation"
		return v.ID, fmt.Sprintf("隔离事件 %q，旧主身份及任期 %q，轮次 %q，受影响操作 %q。请确认旧主已停止或已切断其对网关的访问。仍需核验在途结果，本操作不确认清理。", v.ID, v.Term, v.Round, v.Operations), nil
	}
	if !s.Paused || len(s.Incidents) == 0 {
		return "", "", problem("没有当前暂停事件")
	}
	if len(o.incidents) == 0 && len(s.Incidents) > 1 {
		return "", "", problem("存在多个暂停事件，请用 --incident-id 选择一个事件")
	}
	var selected *api.PauseIncident
	for i := range s.Incidents {
		v := &s.Incidents[i]
		if len(o.incidents) == 0 || o.incidents[0] == v.ID {
			if selected != nil || v.ActionUID != "" {
				return "", "", problem("暂停事件有歧义或正在处理")
			}
			selected = v
		}
	}
	if selected == nil {
		return "", "", problem("暂停事件已变化，请重新查询")
	}
	detail := fmt.Sprintf("暂停事件 %q，原因 %q，未排除风险的入口标识数 %d，Claim 释放阻塞 %t。非预期入口清理结果仍须核实。", selected.ID, reasonCode(selected.Reason), len(s.UnsafeEndpoints), s.ClaimDrainBlocked)
	if o.verb == "resume" {
		if s.DeviceRetiring {
			return "", "", problem("设备已永久退役，无法恢复暂停事件")
		}
		spec.Action = "Resume"
		return selected.ID, detail + "仅恢复此事件，其他暂停及隔离限制继续生效。请先核实可恢复新增映射。", nil
	}
	spec.Action = "Retire"
	if s.Isolation != nil || s.PendingRound != "" || s.ClaimDrainBlocked || len(s.UnsafeEndpoints) > 0 || slices.ContainsFunc(s.Incidents, func(v api.PauseIncident) bool { return v.ActionUID != "" }) {
		return "", "", problem("仍有隔离、未决轮次、入口风险或处理中事件，无法退役")
	}
	var mappings api.NATMappingList
	if err := c.List(ctx, &mappings); err != nil {
		return "", "", err
	}
	var refs []string
	for _, m := range mappings.Items {
		if m.Spec.Gateway == spec.Gateway {
			if len(m.Status.CleanupReviews) > 0 {
				return "", "", problem("仍有待确认的映射清理，无法退役")
			}
			refs = append(refs, m.Namespace+"/"+m.Name)
		}
	}
	var actions api.NATGatewayActionList
	if err := c.List(ctx, &actions); err != nil {
		return "", "", err
	}
	for _, x := range actions.Items {
		a := x.Status
		if x.Spec.Gateway == spec.Gateway && (a.Phase != "Completed" || a.FinishedAt == nil || a.Result != "Succeeded" && a.Result != "Failed" && a.Result != "PartialSuccess") {
			return "", "", problem("仍有未完成的网关操作，无法退役")
		}
	}
	slices.Sort(refs)
	for _, v := range s.Incidents {
		if v.ID != selected.ID {
			detail += fmt.Sprintf("\n其他暂停事件 %q，原因 %q。", v.ID, reasonCode(v.Reason))
		}
	}
	// The controller alone can resolve effective references using source policy,
	// Services, device observations and the private mapping journal.
	return selected.ID, detail + fmt.Sprintf("\n映射声明引用 %d 项 %q。有效引用、Claim 和设备清理由控制器复核。退役后不可恢复使用。", len(refs), refs), nil
}
