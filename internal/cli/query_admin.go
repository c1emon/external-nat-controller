package cli

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/controller"
)

func gatewayView(g *api.NATGateway, detail bool) view {
	s := g.Status
	current := g.Generation > 0 && s.ObservedGeneration == g.Generation && g.UID != "" && s.GatewayUID == string(g.UID) && g.DeletionTimestamp == nil
	ready := "Unknown"
	var conditions []view
	for _, c := range s.Conditions {
		if current && c.Type == "Ready" && c.ObservedGeneration == g.Generation {
			ready = string(c.Status)
		}
		conditions = append(conditions, view{"type": c.Type, "status": c.Status, "reason": reasonCode(c.Reason), "observedGeneration": c.ObservedGeneration, "lastTransitionTime": c.LastTransitionTime})
	}
	r := view{"name": g.Name, "ready": ready, "compatibility": s.Compatibility, "paused": s.Paused, "retiring": s.RetirementInProgress(), "retired": s.Retired, "reason": reasonCode(s.Reason), "stale": !current}
	if !detail {
		return r
	}
	r["accessConfirmed"] = "Unknown"
	if current {
		r["accessConfirmed"] = "False"
		if s.ConfirmedBy != "" {
			r["accessConfirmed"] = "True"
		}
	}
	s.Interfaces = g.Status.DeepCopy().Interfaces
	for i := range s.Interfaces {
		for j, reason := range s.Interfaces[i].Reasons {
			s.Interfaces[i].Reasons[j] = reasonCode(reason)
		}
	}
	r["uid"], r["generation"], r["observedGeneration"] = g.UID, g.Generation, s.ObservedGeneration
	r["conditions"], r["capacity"], r["profiles"], r["interfaces"] = conditions, s.Capacity, s.Profiles, s.Interfaces
	r["revision"], r["deviceRetiring"], r["claimDrainBlocked"] = s.Revision, s.DeviceRetiring, s.ClaimDrainBlocked
	r["confirmationID"], r["pendingAction"], r["frozen"] = s.ConfirmationID, s.PendingAction, s.Frozen
	r["externalIPGroups"], r["groupIdentities"] = g.Spec.ExternalIPGroups, s.ExternalIPGroups
	r["freezeControls"], r["unsafeEndpointCount"], r["pendingRound"] = s.FreezeControls, len(s.UnsafeEndpoints), s.PendingRound
	r["allUntil"], r["writeUntil"] = s.AllUntil, s.WriteUntil
	var incidents []view
	for _, i := range s.Incidents {
		incidents = append(incidents, view{"id": i.ID, "eventID": i.EventID, "reason": reasonCode(i.Reason), "actionUID": i.ActionUID})
	}
	r["incidents"] = incidents
	if s.Isolation != nil {
		r["isolation"] = view{"id": s.Isolation.ID, "term": s.Isolation.Term, "round": s.Isolation.Round, "operations": s.Isolation.Operations, "confirmed": s.Isolation.ConfirmedBy != ""}
	}
	switch {
	case !current:
		r["advice"] = "请等待控制器核对当前网关代次。"
	case s.Isolation != nil && s.Isolation.ConfirmedBy == "":
		r["advice"] = "请隔离旧主并核实在途操作，再确认隔离。"
	case s.Reason == "UnverifiedRound":
		r["advice"] = "请从独立设备记录核实本轮所有请求已结束及 All、Write 两类退避截止时间，再按交接手册提供轮次证据。核清前勿重发或释放 VIP。"
	case s.Retired:
		r["advice"] = "控制器已完成退役。请复核退避、交接和设备侧卸载条件，勿恢复业务。"
	case s.Retiring:
		r["advice"] = "控制器正在核实退役条件，请查询原退役操作，勿重复提交。"
	case s.DeviceRetiring && s.Paused:
		r["advice"] = "设备已永久退役，勿提交恢复。请核清设备事件、引用和未决责任，再处理暂停网关的显式退役。"
	case s.DeviceRetiring:
		r["advice"] = "设备已永久退役。请确认整台网关已冻结，撤回申请并等待清理和 VIP 交接完成。"
	case s.Paused:
		r["advice"] = "请逐项核查暂停事件与设备保护状态，再决定是否恢复。"
	case s.Reason == "GatewayUnknown":
		r["advice"] = "请核对控制器探测日志中的阶段、失败原因及版本一致性。"
	case s.Reason == "ProtectionUnknown":
		r["advice"] = "请核对同一版本的保护摘要和观察覆盖范围。"
	case ready != "True":
		r["advice"] = "请核对接入许可、能力、权限和网关健康状态。"
	}
	return r
}

func actionView(a *api.NATGatewayAction, detail bool) view {
	s := a.Status
	r := view{"name": a.Name, "uid": a.UID, "gateway": a.Spec.Gateway, "action": a.Spec.Action, "phase": reasonCode(s.Phase), "result": reasonCode(s.Result), "reason": reasonCode(s.Reason)}
	if !detail {
		return r
	}
	r["startedAt"], r["finishedAt"], r["observedGeneration"] = s.StartedAt, s.FinishedAt, s.ObservedGeneration
	r["group"], r["firewall"], r["mappingRef"] = a.Spec.Group, a.Spec.Firewall, a.Spec.MappingRef
	r["confirmationID"], r["incidentID"] = a.Spec.ConfirmationID, a.Spec.IncidentID
	r["requestedEntries"] = a.Spec.Entries
	var entries []view
	for _, e := range s.Entries {
		entries = append(entries, view{"entryID": e.EntryID, "incidentID": e.IncidentID, "result": reasonCode(e.Result), "reason": reasonCode(e.Reason)})
	}
	r["entries"] = entries
	if s.Phase != "Completed" {
		r["advice"] = "请按名称查询本操作的最终结果，避免重复提交。"
	} else if s.Result != "Succeeded" {
		r["advice"] = "请检查受影响的入口和当前事件 ID，再决定是否重试。"
	}
	return r
}

func claimView(c *controller.VIPReservationClaim, detail bool) view {
	s, p := c.Status, c.Spec
	r := view{"name": c.Name, "vip": p.VIP, "protocol": p.Protocol, "servicePort": p.ServicePort, "intent": p.Intent, "result": "Pending"}
	if p.ServiceRef != nil {
		r["serviceUID"] = p.ServiceRef.UID
	}
	if c.UID != "" && c.Generation > 0 && s.ObservedGeneration == c.Generation && p.RequestID != "" && s.RequestID == p.RequestID && s.Result != "" &&
		(s.Result != "Released" || p.Intent == "Release") && (s.Result != "Reserved" || p.Intent == "Reserve") {
		r["result"], r["reason"] = reasonCode(s.Result), reasonCode(s.Reason)
	}
	if detail {
		r["generation"], r["observedGeneration"], r["deleting"] = c.Generation, s.ObservedGeneration, c.DeletionTimestamp != nil
		if r["result"] != "Released" && r["result"] != "Reserved" {
			r["advice"] = "请核对负载均衡控制器对当前代次和请求的回执，释放确认前保留申请。"
		}
	}
	return r
}
