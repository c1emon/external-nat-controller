package controller

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type cleanupReview struct {
	EntryID, IncidentID, ConfirmedBy string
	Reported                         bool
}

func (v *responsibility) entryID() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(v.Mapping.MappingID+"/"+v.Version+"/"+v.EndpointVersion)))
}

func (v *responsibility) reviewable() bool {
	return v.Cleaning && !v.Withdrawn && v.Version != "" && v.Op != nil && !v.Op.Pending && (v.CreateOp == nil || !v.CreateOp.Pending) && !v.risky() && !v.Creating
}

func (c *cycle) publicReviews(s *api.NATMappingStatus, q mapping.Request) {
	g := c.batch.Gateway
	r := c.db[string(q.App.UID)]
	if g == nil || r == nil || q.Reason != "" && q.Reason != "WaitingService" || !c.snap.Policy.Reference(q.App.Namespace, target(q.App).Namespace) {
		return
	}
	for _, v := range r.Entries {
		if v.Review == nil || !v.reviewable() {
			continue
		}
		m := v.Mapping
		ip, err := netip.ParseAddr(m.TargetAddress)
		access := mapping.Access{Namespace: q.App.Namespace, Mode: m.Mode, Protocol: m.Protocol, Group: string(v.Group), VIP: ip, External: m.ExternalPort, Service: m.TargetPort}
		if err != nil || mapping.EntryMode(g.Spec, ip) != m.Mode || access.Match(g.Spec.Policies) != mapping.Allowed {
			continue
		}
		s.CleanupReviews = append(s.CleanupReviews, api.CleanupReview{
			CleanupEntry: api.CleanupEntry{EntryID: api.ActionID(v.Review.EntryID), IncidentID: api.ActionID(v.Review.IncidentID)},
			Protocol:     m.Protocol, Address: m.ExternalAddress, Target: m.TargetAddress,
			Port: int32(m.ExternalPort), TargetPort: int32(m.TargetPort),
		})
	}
	slices.SortFunc(s.CleanupReviews, func(a, b api.CleanupReview) int { return strings.Compare(string(a.EntryID), string(b.EntryID)) })
}

func (c *cycle) cleanupActions(ctx context.Context) error {
	g := c.batch.Gateway
	if g == nil {
		return nil
	}
	f := c.input.Facts
	// Expose a manual review only when automatic deletion cannot progress.
	for _, r := range c.db {
		if r.GatewayUID != string(g.UID) {
			continue
		}
		for _, v := range r.Entries {
			if v.reviewable() && v.Review == nil && g.Status.PendingRound == "" && g.Status.Isolation == nil && f.Reason != "" && !f.InvalidatedRead {
				v.Review = &cleanupReview{EntryID: v.entryID(), IncidentID: fresh()}
				if err := c.persist(ctx, r); err != nil {
					return err
				}
			}
		}
	}
	for i := range c.batch.Actions {
		x := &c.batch.Actions[i]
		if x.Spec.Action != "ConfirmMappingCleanup" || completed(x.Status) || x.Spec.MappingRef == nil {
			continue
		}
		if err := c.confirmEntries(ctx, x); err != nil {
			return err
		}
	}
	return nil
}

func (c *cycle) confirmEntries(ctx context.Context, x *api.NATGatewayAction) error {
	ref := x.Spec.MappingRef
	r := c.db[string(ref.UID)]
	g := c.batch.Gateway
	if r != nil && (r.App.Name != string(ref.Name) || r.App.Namespace != string(ref.Namespace) || r.GatewayUID != string(g.UID)) {
		r = nil
	}
	n := 0
	for _, item := range x.Spec.Entries {
		var v *responsibility
		if r != nil {
			for _, entry := range r.Entries {
				if review := entry.Review; review != nil && review.EntryID == string(item.EntryID) && review.IncidentID == string(item.IncidentID) {
					v = entry
					break
				}
			}
		}
		index := slices.IndexFunc(x.Status.Entries, func(a api.ActionEntry) bool { return a.CleanupEntry == item })
		if index < 0 {
			result := api.ActionEntry{CleanupEntry: item, Result: "Failed", Reason: "StaleIncident"}
			if v != nil {
				if v.Review.ConfirmedBy == "" && v.reviewable() && v.entryID() == v.Review.EntryID && c.canConfirm(ctx, v) {
					v.Review.ConfirmedBy = string(x.UID)
					v.Withdrawn = true
					if err := c.persist(ctx, r); err != nil {
						return err
					}
				}
				if v.Review.ConfirmedBy == string(x.UID) {
					result.Result = "Succeeded"
					result.Reason = "CleanupConfirmed"
				}
			}
			index = len(x.Status.Entries)
			x.Status.Entries = append(x.Status.Entries, result)
			if err := c.Client.Status().Update(ctx, x); err != nil {
				return err
			}
		}
		if x.Status.Entries[index].Result == "Succeeded" {
			n++
			if v != nil && v.Review.ConfirmedBy == string(x.UID) && !v.Review.Reported {
				v.Review.Reported = true
				if err := c.persist(ctx, r); err != nil {
					return err
				}
			}
		}
	}
	x.Status.Result = "PartialSuccess"
	if n == len(x.Spec.Entries) {
		x.Status.Result = "Succeeded"
	} else if n == 0 {
		x.Status.Result = "Failed"
	}
	now := meta.Now()
	x.Status.Phase = "Completed"
	x.Status.Reason = "EntriesChecked"
	x.Status.FinishedAt = &now
	return c.Client.Status().Update(ctx, x)
}

func (c *cycle) canConfirm(ctx context.Context, v *responsibility) bool {
	g := c.batch.Gateway
	f := c.input.Facts
	if g.Status.PendingRound != "" || g.Status.Isolation != nil || f.InvalidatedRead || !clearView(f.Observation) || !c.sameRecords(ctx, c.db) || !c.writeCurrent(ctx) {
		return false
	}
	// Never turn an operator assertion into a substitute for a missing
	// version fence or a contradictory device view.
	return v.pastWrites(f.Observation) && mapping.Withdrawn(v.Mapping, v.Version, f.Observation, true)
}

func (v *responsibility) expireReview() {
	if v.Review != nil && v.Review.ConfirmedBy == "" {
		v.Review = nil
	}
}

func (v *responsibility) pastWrites(o gateway.Observation) bool {
	return (v.Op == nil || !v.Op.Pending) && (v.CreateOp == nil || !v.CreateOp.Pending) && v.pastVersions(o)
}

// A complete absence may settle a pending Delete and its original write
// only once the revision covers every receipt and observed attempt.
func (v *responsibility) pastVersions(o gateway.Observation) bool {
	if o.Revision == nil || !gateway.ValidVersion(*o.Revision) {
		return false
	}
	rev := *o.Revision
	if !v.currentVersion(rev) {
		return false
	}
	for _, op := range []*operation{v.Op, v.CreateOp} {
		if op != nil && (!gateway.ValidVersion(op.Expected) || gateway.Compare(rev, op.Expected) <= 0 || op.Revision != "" && (!gateway.ValidVersion(op.Revision) || gateway.Compare(rev, op.Revision) < 0)) {
			return false
		}
	}
	return true
}
