package controller

import (
	"bytes"
	"context"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"time"
)

func (e *Engine) changedRecord(ctx context.Context, r *record) error {
	d, err := encode(r.journal)
	if err != nil {
		return err
	}
	if bytes.Equal(d["journal"], r.secret.Data["journal"]) {
		return nil
	}
	return e.persist(ctx, r)
}
func (v *responsibility) inspect(o gateway.Observation, eligible bool) mapping.Evidence {
	p := v.prior()
	result := mapping.Inspect(p.Intent, o, &p.Evidence)
	if result.Accepted == mapping.Yes {
		v.Version = result.MappingVersion
		v.Rejection = ""
		v.RetryAfter = time.Time{}
		v.Phase = result.Phase
		if v.Op != nil && v.Op.Kind == "Create" {
			v.Op.Pending = false
		}
		// The original create won the race against a fencing delete.
		// A newer revision excludes the delayed delete. Keep a still
		// authorized declaration, but never undo a local withdrawal.
		if !v.Cleaning && v.Op != nil && v.Op.Kind == "Delete" && v.CreateOp != nil &&
			v.CreateOp.Pending && clearView(o) && gateway.Compare(*o.Revision, v.Op.Expected) > 0 {
			v.Op, v.CreateOp = v.CreateOp, nil
			v.Op.Pending = false
		}
		for _, d := range o.Mappings {
			if d.Mapping.MappingID == v.Mapping.MappingID {
				if boundedDetail(d.Deviations) {
					v.Deviations = d.Deviations
				} else {
					v.RiskUnknown = true
				}
			}
		}
		positive := eligible && !v.Cleaning && !result.Uncertain && mapping.CompleteCoverage(o.Coverage)
		for _, next := range result.History() {
			if v.EndpointVersion == "" || gateway.Compare(next.EndpointVersion, v.EndpointVersion) > 0 {
				v.EndpointVersion = next.EndpointVersion
			}
			if !positive {
				var old mapping.Entry
				for _, h := range v.History {
					if h.EndpointKey == next.EndpointKey {
						old = h.Entry
					}
				}
				if next.Commit == mapping.No {
					old.Commit = mapping.No
				}
				old.Runtime = mapping.Unknown
				next.Entry = old
			}
			found := false
			for i, h := range v.History {
				if next.EndpointKey == h.EndpointKey {
					v.History[i] = next
					found = true
					break
				}
			}
			if !found {
				v.History = append(v.History, next)
			}
		}
	}
	v.negative(o)
	return result
}
func (v *responsibility) negative(o gateway.Observation) {
	p := v.prior()
	v.History = mapping.Contrary(p.Intent, o, p.Evidence).History()
	for _, h := range v.History {
		if !h.InvalidatedAt.IsZero() && (v.EndpointVersion == "" || gateway.Compare(h.EndpointVersion, v.EndpointVersion) > 0) {
			v.EndpointVersion = h.EndpointVersion
		}
	}
}
func eligible(r mapping.Request, v *responsibility, f mapping.Facts, plans []mapping.Plan, current bool) bool {
	if !current || r.OverLimit || v.Op != nil && v.Op.Pending {
		return false
	}
	count := 0
	for _, p := range plans {
		if p.Index >= 0 && p.Mapping.MappingID == v.Mapping.MappingID {
			if p.Reason != "Existing" && p.Action != mapping.Add {
				return false
			}
			count++
		}
	}
	if count != 1 {
		return false
	}
	if r.App == nil || r.App.DeletionTimestamp != nil || r.Reason != "" || v.Cleaning || f.Reason != "" || r.Gateway == nil || r.Gateway.Status.Paused || r.Gateway.Status.ConfirmedBy == "" {
		return false
	}
	for _, choice := range r.Choices {
		c, why := choice.Select(f.Decisions)
		if why == "" && (v.Version != "" || c.Reservation == v.Reservation) && c.Mapping.MappingID == v.Mapping.MappingID {
			return true
		}
	}
	return false
}
