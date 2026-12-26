package controller

import (
	"context"
	"sync"

	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type Snapshot struct {
	Policy                     *mapping.Policy
	Source, Committed, Version string
	Current                    bool
}

type Store struct {
	Reader    client.Reader
	Writer    client.Writer
	Namespace string
	mu        sync.Mutex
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
	err := s.Reader.Get(ctx, key(SnapshotName), &old)
	if client.IgnoreNotFound(err) != nil {
		return out
	}
	if err == nil {
		out.Version = old.ResourceVersion
		out.Committed = old.Data["source"]
		if out.Committed != "" {
			out.Policy = mapping.ParsePolicy(old.Data[file])
		}
		if old.DeletionTimestamp != nil {
			return out
		}
		out.Current = out.Policy != nil && out.Source == out.Committed && src.Data[file] == old.Data[file]
	}
	if guard == nil || out.Current || out.Source == "" || mapping.ParsePolicy(src.Data[file]) == nil || !guard(out) {
		return out
	}
	obj := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: SnapshotName, Namespace: s.Namespace, ResourceVersion: old.ResourceVersion}, Data: map[string]string{"source": out.Source, file: src.Data[file]}}
	if err == nil {
		_ = s.Writer.Update(ctx, obj)
	} else {
		_ = s.Writer.Create(ctx, obj)
	}
	var got core.ConfigMap
	if s.Reader.Get(ctx, key(SnapshotName), &got) != nil || got.DeletionTimestamp != nil {
		return Snapshot{Source: out.Source}
	}
	if got.Data["source"] == out.Source && got.Data[file] == src.Data[file] {
		return Snapshot{mapping.ParsePolicy(got.Data[file]), out.Source, out.Source, got.ResourceVersion, true}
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
