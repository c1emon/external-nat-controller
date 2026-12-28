package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"slices"
	"strings"
)

// Device evidence can outlive the plugin event. Bind the local acknowledgement
// to a stopped logical version, never just the mapping name.
func violationKeys(f mapping.Facts) []string {
	var keys []string
	for _, o := range []*gateway.Observation{&f.Observation, f.Additional} {
		if o == nil {
			continue
		}
		for _, d := range o.Mappings {
			reason := ""
			for _, x := range d.Deviations {
				if x.ExternalPort != nil && *x.ExternalPort != d.Mapping.ExternalPort ||
					d.Mapping.Mode == "Firewall" && x.TargetPort != nil && *x.TargetPort != d.Mapping.TargetPort {
					reason = "PortViolation"
				}
			}
			for _, r := range d.Reasons {
				if r == "PortViolation" || r == "IsolationViolation" {
					reason = r
				}
			}
			if reason != "" {
				keys = append(keys, d.Mapping.MappingID+"/"+d.MappingVersion+"/"+reason)
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func captureViolations(s *api.NATGatewayStatus, f mapping.Facts) {
	keys := violationKeys(f)
	if len(keys) == 0 {
		if !f.InvalidatedRead && clearView(f.Observation) {
			s.Acknowledged = nil
		}
		return
	}
	for _, k := range keys {
		if slices.Contains(s.Acknowledged, k) || slices.ContainsFunc(s.Incidents, func(x api.PauseIncident) bool { return slices.Contains(x.Evidence, k) }) {
			continue
		}
		s.Paused = true
		s.Incidents = append(s.Incidents, api.PauseIncident{ID: fresh(), Reason: "ViolationEvidence", Evidence: []string{k}})
	}
}

func eventEvidence(event gateway.Incident, f mapping.Facts) []string {
	var evidence []string
	for _, key := range violationKeys(f) {
		id, _, _ := strings.Cut(key, "/")
		if slices.Contains(event.MappingIDs, id) && strings.HasSuffix(key, "/"+event.Reason) {
			evidence = append(evidence, key)
		}
	}
	return evidence
}
