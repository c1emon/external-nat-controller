package cli

import (
	"maps"
	"strconv"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
)

func mappingViews(a *api.NATMapping, detail, expand bool) []view {
	s := a.Status
	ns := string(a.Spec.ServiceRef.Namespace)
	if ns == "" {
		ns = a.Namespace
	}
	r := view{"namespace": a.Namespace, "name": a.Name, "gateway": a.Spec.Gateway, "service": ns + "/" + string(a.Spec.ServiceRef.Name)}
	if detail {
		r["uid"], r["generation"], r["observedGeneration"] = a.UID, a.Generation, s.ObservedGeneration
	}
	current := a.UID != "" && a.Generation > 0 && s.ObservedGeneration == a.Generation && (s.StartedUID == "" || s.StartedUID == string(a.UID))
	denied := s.Reason == "ReferenceDenied" || s.Reason == "PolicyUnknown"
	switch {
	case a.DeletionTimestamp != nil:
		r["status"] = "Deleting"
	case !current:
		r["status"] = "PendingVerification"
	case denied || s.Reason == "Withdrawn":
		r["status"], r["reason"] = s.Reason, s.Reason
	case s.Summary == nil:
		r["status"], r["reason"] = "PendingVerification", reasonCode(s.Reason)
	default:
		t := s.Summary
		r["status"], r["confirmed"], r["attempted"], r["waiting"], r["lastCheckedAt"] = t.State, t.Confirmed, t.Attempted, t.Waiting, t.LastCheckedAt
		if t.Limit > 0 || t.Unexpanded > 0 || s.Reason == "CapacityExceeded" {
			r["incomplete"], r["limit"], r["listed"], r["unexpanded"], r["lowerBound"] = true, t.Limit, t.Listed, t.Unexpanded, t.LowerBound
		}
		r["reason"] = mappingReasons(s)
	}
	if detail {
		// Withdrawn stops current expansion, but the controller can still
		// publish authorized cleanup reviews while deletion is in progress.
		if current && !denied {
			r["cleanupReviews"] = s.CleanupReviews
		}
		switch {
		case r["status"] == "Deleting":
			r["advice"] = "请先核实旧入口清理进度。"
		case r["status"] == "PendingVerification":
			r["advice"] = "请等待控制器核对当前申请代次。"
		case denied:
			r["advice"] = "请核对命名空间引用策略。"
		case r["incomplete"] == true:
			r["advice"] = "请缩小申请展开范围并核对容量。"
		case r["status"] == "Degraded":
			r["advice"] = "请核对 runtimeVerified 和 previouslyConfirmed，历史确认不能证明当前健康。"
		case r["status"] != "Ready":
			r["advice"] = "请检查入口阻塞原因、地址可用性和保留状态。"
		}
	}
	if current && !denied && s.Reason != "Withdrawn" && a.DeletionTimestamp == nil && s.Summary != nil && (detail || expand) {
		entries := mappingEntries(a)
		if detail {
			r["entries"] = entries
		} else if len(entries) > 0 {
			delete(r, "lastCheckedAt")
			r["summaryReason"] = r["reason"]
			delete(r, "reason")
			for _, e := range entries {
				maps.Copy(e, r)
			}
			return entries
		}
	}
	return []view{r}
}

// Keep all distinct known blockers alongside the controller's aggregate.
func mappingReasons(s api.NATMappingStatus) string {
	var reasons []string
	seen := map[string]bool{"": true, "Existing": true}
	add := func(raw string) {
		code := reasonCode(raw)
		if !seen[code] {
			seen[code] = true
			reasons = append(reasons, code)
		}
	}
	add(s.Reason)
	for _, d := range s.Decisions {
		add(d.Reason)
	}
	for _, m := range s.Mappings {
		add(m.Reason)
		for _, w := range m.Waiting {
			add(w.Reason)
		}
	}
	return strings.Join(reasons, ",")
}

func mappingEntries(a *api.NATMapping) []view {
	rows := []view{}
	byID := map[string]api.Decision{}
	seen := map[string]bool{}
	for _, d := range a.Status.Decisions {
		if d.MappingID != "" {
			byID[d.MappingID] = d
		}
	}
	base := func(index int32, d api.Decision) view {
		group := "#" + strconv.Itoa(int(index))
		if index >= 0 && int(index) < len(a.Spec.Mappings) && a.Spec.Mappings[index].Name != "" {
			group = string(a.Spec.Mappings[index].Name)
		}
		return view{"requestGroup": group, "index": index, "claimName": d.ClaimName, "claimState": d.ClaimState, "reservationMode": d.ReservationMode, "desiredMode": d.DesiredMode, "decisionReason": reasonCode(d.Reason)}
	}
	for _, m := range a.Status.Mappings {
		seen[m.MappingID] = true
		b := base(m.Index, byID[m.MappingID])
		b["group"], b["family"], b["mode"], b["protocol"] = m.Group, m.Family, m.Mode, m.Protocol
		b["address"], b["externalPort"], b["targetAddress"], b["targetPort"] = m.ExternalAddress, m.ExternalPort, m.TargetAddress, m.TargetPort
		b["reason"], b["eligible"], b["configSynced"] = reasonCode(m.Reason), m.Eligible, m.ConfigSynced
		b["mappingVersion"] = m.MappingVersion
		for _, ep := range m.Endpoints {
			e := maps.Clone(b)
			e["kind"], e["address"], e["endpointVersion"] = "Endpoint", ep.Address, ep.EndpointVersion
			e["eligible"], e["configSynced"], e["applied"], e["runtimeVerified"] = ep.Eligible, ep.ConfigSynced, ep.Applied, ep.RuntimeVerified
			e["previouslyConfirmed"], e["lastAppliedAt"], e["lastCheckedAt"] = ep.PreviouslyConfirmed, ep.LastAppliedAt, ep.LastCheckedAt
			rows = append(rows, e)
		}
		for _, w := range m.Waiting {
			e := maps.Clone(b)
			e["kind"], e["address"], e["reason"] = "Waiting", w.Address, reasonCode(w.Reason)
			rows = append(rows, e)
		}
		if len(m.Endpoints)+len(m.Waiting) == 0 {
			b["kind"] = "Logical"
			rows = append(rows, b)
		}
	}
	for _, d := range a.Status.Decisions {
		if d.MappingID != "" && seen[d.MappingID] {
			continue
		}
		e := base(d.Index, d)
		e["kind"], e["reason"], e["eligible"] = "Decision", reasonCode(d.Reason), d.Eligible
		e["family"], e["protocol"], e["address"], e["targetAddress"] = d.Family, d.Protocol, d.ExternalAddress, d.TargetAddress
		if d.ExternalPort != 0 {
			e["externalPort"] = d.ExternalPort
		}
		if d.TargetPort != 0 {
			e["targetPort"] = d.TargetPort
		}
		rows = append(rows, e)
	}
	return rows
}
