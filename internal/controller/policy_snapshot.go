package controller

import (
	"context"
	"log/slog"
	"sync"

	"external-nat.clemon.icu/controller/internal/mapping"

	auth "k8s.io/api/authentication/v1"
	core "k8s.io/api/core/v1"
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
	Reader      client.Reader
	Writer      client.Writer
	Namespace   string
	Controller  string
	ClaimAccess bool
	mu          sync.Mutex
}

func (s *Store) Read(ctx context.Context) Snapshot { return s.sync(ctx, nil) }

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
	if s.Reader.Get(ctx, key(SnapshotName), &old) != nil || old.UID == "" || old.ResourceVersion == "" {
		return out
	}
	out.Version = old.ResourceVersion
	out.Committed = old.Data["source"]
	if out.Committed != "" {
		out.Policy = mapping.ParsePolicy(old.Data[file])
	}
	// Only a pristine installation seed may lack a committed policy.
	if out.Policy == nil && (len(old.Data) != 1 || old.Data[claimRequesterKey] == "") {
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
	if guard == nil || out.Current || out.Source == "" {
		return out
	}
	next := mapping.ParsePolicy(src.Data[file])
	if next == nil || !guard(out) {
		return out
	}
	obj := old.DeepCopy()
	obj.Data = map[string]string{"source": out.Source, file: src.Data[file]}
	requester := out.claimRequester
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
	_ = s.Writer.Update(ctx, obj)
	var got core.ConfigMap
	if s.Reader.Get(ctx, key(SnapshotName), &got) != nil || got.DeletionTimestamp != nil || got.UID != old.UID {
		return Snapshot{Source: out.Source}
	}
	if got.Data["source"] == out.Source && got.Data[file] == src.Data[file] &&
		got.Data[claimRequesterKey] == requester {
		return Snapshot{Policy: next, Source: out.Source, Committed: out.Source, Version: got.ResourceVersion, Current: true, claimRequester: requester}
	}
	if got.ResourceVersion != old.ResourceVersion {
		return Snapshot{Source: out.Source}
	}
	return out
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
			if !s.Policy.Reference(r.App.Namespace, v.Service.Namespace) || s.Policy.ReservationMode(v.Owner.Class) == "" {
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
