package controller

import (
	"context"
	"slices"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (s *Store) validController() bool {
	sa, found := strings.CutPrefix(s.Controller, "system:serviceaccount:")
	ns, name, ok := strings.Cut(sa, ":")
	return found && ok &&
		len(validation.IsDNS1123Label(ns)) == 0 && len(validation.IsDNS1123Subdomain(name)) == 0
}

// A missing marker is not an independent installation. Only the installer
// can seed the snapshot, and only a verified drain can restore "none".
func (s *Store) matchesClaims(requester string, p *mapping.Policy) bool {
	if s.ClaimAccess && !s.validController() {
		return false
	}
	if requester == noClaims {
		return p == nil || !p.Cooperative()
	}
	return s.ClaimAccess && requester == s.Controller
}

// The source may be absent during cleanup. Current is checked separately
// for new work. This gate never contacts the optional Claim API.
func (s *Store) claimReady(ctx context.Context, db inventory) bool {
	st := s.Read(ctx)
	if !s.claimPolicyReady(st) {
		return false
	}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation == "Cooperative" && (st.claimRequester == noClaims || v.Requester != st.claimRequester) {
				return false
			}
		}
	}
	return true
}

func (s *Store) claimPolicyReady(st Snapshot) bool {
	return st.Policy != nil && s.matchesClaims(st.claimRequester, st.Policy)
}

// Called from the serialized global sweep. drained must check the complete
// live Claim inventory, risks, journal versions and writer term before CAS.
func (s *Store) resetClaims(ctx context.Context, db inventory, drained func(context.Context, inventory) (bool, error)) error {
	if !s.ClaimAccess {
		return nil
	}
	st := s.Read(ctx)
	if !st.Current || st.Policy.Cooperative() || st.claimRequester == noClaims {
		return nil
	}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation == "Cooperative" {
				return nil
			}
		}
	}
	key := client.ObjectKey{Namespace: s.Namespace, Name: SnapshotName}
	var old core.ConfigMap
	if err := s.Reader.Get(ctx, key, &old); err != nil {
		return err
	}
	if old.ResourceVersion != st.Version {
		return errChanged
	}
	if drained == nil || old.Data[claimRequesterKey] != s.Controller {
		return errSync
	}
	ready, err := drained(ctx, db)
	if err != nil || !ready {
		return err
	}
	if latest := s.Read(ctx); !latest.Current || latest.Version != st.Version || latest.Source != st.Source {
		return errChanged
	}
	old.Data[claimRequesterKey] = noClaims
	updateErr := s.Writer.Update(ctx, &old)
	var got core.ConfigMap
	if s.Reader.Get(ctx, key, &got) != nil || got.UID != old.UID || got.DeletionTimestamp != nil || got.Data[claimRequesterKey] != noClaims {
		if updateErr != nil {
			return updateErr
		}
		return errSync
	}
	return nil
}

func (e *Engine) claimsDrained(ctx context.Context, db inventory) (bool, error) {
	if !e.ClaimAccess || !e.watchReady() {
		return false, nil
	}
	independent := map[string]bool{}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation != "Independent" || v.RiskUnknown {
				return false, nil
			}
			for _, risk := range v.Risks {
				if !scopedRisk(risk) {
					return false, nil
				}
			}
			independent[endpointName(v.Candidate)] = true
		}
	}
	// Only a risk positively scoped to an independent journal may remain.
	// It still blocks normal endpoint reuse.
	blocks := func(k string) bool { return !independent[k] }
	for _, r := range db {
		for _, v := range r.Entries {
			if affectedBy(v, blocks) {
				return false, nil
			}
		}
	}
	var list VIPReservationClaimList
	if err := e.Reader.List(ctx, &list); err != nil {
		return false, err
	}
	for _, x := range list.Items {
		if strings.HasPrefix(x.Name, claimPrefix) || x.Spec.Requester == e.Controller {
			return false, nil
		}
	}
	clear, err := e.gatewayRisksClear(ctx, func(s api.NATGatewayStatus) bool {
		return s.PendingRound != "" || s.ClaimDrainBlocked || slices.ContainsFunc(s.UnsafeEndpoints, blocks)
	})
	if err != nil || !clear {
		return false, err
	}
	if !e.sameRecords(ctx, db) || !e.writer.check(ctx) {
		return false, errSync
	}
	return true, nil
}
