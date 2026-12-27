package controller

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"external-nat.clemon.icu/controller/internal/mapping"
	auth "k8s.io/api/authentication/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	claimRequesterKey = "claimRequester"
	noClaims          = "none"
)

type Snapshot struct {
	Policy                     *mapping.Policy
	Source, Committed, Version string
	Current                    bool
	claimRequester             string
}

type Store struct {
	Reader                     client.Reader
	Writer                     client.Writer
	Namespace                  string
	Controller                 string
	ClaimAccess, EnforceClaims bool
	mu                         sync.Mutex
}

func (s *Store) Read(ctx context.Context) Snapshot { return s.sync(ctx, nil) }

func (s *Store) validController() bool {
	sa, found := strings.CutPrefix(s.Controller, "system:serviceaccount:")
	ns, name, ok := strings.Cut(sa, ":")
	return found && ok &&
		len(validation.IsDNS1123Label(ns)) == 0 && len(validation.IsDNS1123Subdomain(name)) == 0
}

// A missing marker is not an independent installation. Only the installer
// can seed the snapshot, and only a verified drain can restore "none".
func (s *Store) matchesClaims(requester string, p *mapping.Policy) bool {
	if !s.EnforceClaims {
		return true
	}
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
	if !s.EnforceClaims {
		return true
	}
	st := s.Read(ctx)
	if st.Policy == nil || !s.matchesClaims(st.claimRequester, st.Policy) {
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

// Before replacing the sole committed policy, account for revocations
// against the old snapshot. A nil guard makes this a read-only operation.
func (s *Store) sync(ctx context.Context, guard func(Snapshot) bool) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	var src, old core.ConfigMap
	key := func(n string) client.ObjectKey { return client.ObjectKey{Namespace: s.Namespace, Name: n} }
	var out Snapshot
	const file = "policy.yaml"
	if s.Reader.Get(ctx, key(PolicyName), &src) == nil && src.DeletionTimestamp == nil {
		out.Source = string(src.UID) + "/" + src.ResourceVersion
	}
	err := s.Reader.Get(ctx, key(SnapshotName), &old)
	if client.IgnoreNotFound(err) != nil || s.EnforceClaims && (err != nil || old.UID == "" || old.ResourceVersion == "") {
		return out
	}
	if err == nil {
		out.Version = old.ResourceVersion
		out.Committed = old.Data["source"]
		if out.Committed != "" {
			out.Policy = mapping.ParsePolicy(old.Data[file])
		}
		// Only a pristine installation seed may lack a committed policy.
		if s.EnforceClaims && out.Policy == nil && (len(old.Data) != 1 || old.Data[claimRequesterKey] == "") {
			return out
		}
		if old.DeletionTimestamp != nil {
			return out
		}
		out.claimRequester = old.Data[claimRequesterKey]
		if !s.matchesClaims(out.claimRequester, out.Policy) {
			return out
		}
		out.Current = out.Policy != nil && out.Source == out.Committed && src.Data[file] == old.Data[file]
	}
	if guard == nil || out.Current || out.Source == "" {
		return out
	}
	next := mapping.ParsePolicy(src.Data[file])
	if next == nil || !guard(out) {
		return out
	}
	obj := old.DeepCopy()
	if err != nil {
		obj.ObjectMeta = meta.ObjectMeta{Name: SnapshotName, Namespace: s.Namespace}
	}
	obj.Data = map[string]string{"source": out.Source, file: src.Data[file]}
	requester := out.claimRequester
	if s.EnforceClaims {
		if next.Cooperative() {
			if !s.ClaimAccess {
				return out
			}
			// Verify the API client's actual identity before pinning it. A
			// typo must not require a manual edit to the durable snapshot.
			if requester == noClaims || out.Policy == nil {
				var review auth.SelfSubjectReview
				if s.Writer.Create(ctx, &review) != nil || review.Status.UserInfo.Username != s.Controller {
					slog.Warn("Cannot verify configured Claim requester against API identity")
					return out
				}
			}
			requester = s.Controller
		}
		obj.Data[claimRequesterKey] = requester
	}
	if err == nil {
		_ = s.Writer.Update(ctx, obj)
	} else {
		_ = s.Writer.Create(ctx, obj)
	}
	var got core.ConfigMap
	if s.Reader.Get(ctx, key(SnapshotName), &got) != nil || got.DeletionTimestamp != nil || err == nil && got.UID != old.UID {
		return Snapshot{Source: out.Source}
	}
	if got.Data["source"] == out.Source && got.Data[file] == src.Data[file] &&
		(!s.EnforceClaims || got.Data[claimRequesterKey] == requester) {
		return Snapshot{Policy: next, Source: out.Source, Committed: out.Source, Version: got.ResourceVersion, Current: true, claimRequester: requester}
	}
	if got.ResourceVersion != old.ResourceVersion {
		return Snapshot{Source: out.Source}
	}
	return out
}

// Called from the serialized global sweep. drained must check the complete
// live Claim inventory, risks, journal versions and writer term before CAS.
func (s *Store) resetClaims(ctx context.Context, db inventory, drained func(context.Context, inventory) (bool, error)) error {
	if !s.EnforceClaims || !s.ClaimAccess {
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

func (e *Engine) revoke(ctx context.Context, db inventory, s Snapshot) bool {
	if s.Policy == nil {
		return true
	}
	for _, r := range db {
		dirty := false
		for _, v := range r.Entries {
			if v.Cleaning {
				continue
			}
			if !s.Policy.Reference(r.App.Namespace, v.Service.Namespace) || s.Policy.VIP.ByClass[v.Owner.Class] == "" && s.Policy.VIP.Default == "" {
				v.Cleaning = true
				dirty = true
			}
		}
		if dirty && e.persist(ctx, r) != nil {
			return false
		}
	}
	return true
}
