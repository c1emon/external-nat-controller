package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"strings"
	"time"
)

const prefix = "external-nat-mapping-"
const purpose = "external-nat.clemon.icu/mapping"

type operation struct {
	ID, Term, Round, Kind, Expected, Outcome, Revision string
	Pending                                            bool
	Effects                                            []string
	RetryAfter                                         time.Time
}
type responsibility struct {
	RiskUnknown            bool
	RetryAfter             time.Time
	Rejection              string
	Phase, EndpointVersion string
	Deviations             []gateway.Deviation
	CreateOp               *operation
	RenewID                string
	Creating, Invalidated  bool
	mapping.Candidate
	Service                           client.ObjectKey
	Generation                        int64
	Policy, Base, Version             string
	RequestID, ReservationUID, Intent string
	ReservationGeneration             int64
	Cleaning, Withdrawn               bool
	Op                                *operation
	History                           []mapping.History
	Risks                             []gateway.Risk
}
type journal struct {
	Deletion                                     string
	Format                                       int
	UID, AppUID, Gateway, GatewayUID, Connection string
	App                                          client.ObjectKey
	Entries                                      map[string]*responsibility
}
type record struct {
	journal
	secret *core.Secret
}
type inventory map[string]*record

func (v *responsibility) prior() mapping.Prior {
	i := mapping.Intent{Mapping: v.Mapping, BaseRevision: v.Base, MappingVersion: v.Version}
	e, _ := mapping.RestoreHistory(i, v.History)
	return mapping.Prior{Pending: v.Op != nil && v.Op.Pending, Candidate: v.Candidate, Intent: i, Evidence: e, Cleaning: v.Cleaning}
}
func (db inventory) Prior(name string) (p []mapping.Prior) {
	for _, r := range db {
		if r.Gateway == name {
			for _, v := range r.Entries {
				if !v.Withdrawn && (v.Version != "" || v.Op != nil && v.Op.Pending) {
					p = append(p, v.prior())
				}
			}
		}
	}
	return
}
func (j journal) valid() bool {
	if j.Format != 1 || j.AppUID == "" || j.App.Name == "" || j.App.Namespace == "" || j.Gateway == "" || j.GatewayUID == "" || j.Connection == "" || j.Entries == nil || j.UID == "" && len(j.Entries) > 0 {
		return false
	}
	for id, v := range j.Entries {
		if v == nil || v.Owner.MappingUID != j.AppUID || v.Owner.GatewayUID != j.GatewayUID || v.Generation < 1 || v.Policy == "" || v.Service.Name == "" || v.Service.Namespace == "" || v.Group == "" || v.Reservation != "Independent" && v.Reservation != "Cooperative" {
			return false
		}
		m, err := mapping.Identify(v.Owner, v.Mapping)
		if err != nil || id != m.MappingID || id != v.Mapping.MappingID || m.Mode != "DNAT" || m.Family != "IPv4" || m.Protocol != "TCP" || m.AddressType != "Static" {
			return false
		}
		if v.Version != "" && (!gateway.ValidVersion(v.Base) || !gateway.ValidVersion(v.Version) || gateway.Compare(v.Version, v.Base) <= 0) || v.Withdrawn && !v.Cleaning {
			return false
		}
		if _, ok := mapping.RestoreHistory(v.prior().Intent, v.History); !ok {
			return false
		}
		if o := v.Op; o != nil && (o.ID == "" || o.Term == "" || o.Round == "" || o.Kind != "Create" && o.Kind != "Delete" || !gateway.ValidVersion(o.Expected) || !gateway.ValidVersion(v.Base)) {
			return false
		}
	}
	return true
}
func encode(j journal) (map[string][]byte, error) {
	if !j.valid() {
		return nil, errSync
	}
	b, err := json.Marshal(j, json.Deterministic(true))
	if err != nil {
		return nil, errSync
	}
	sum := sha256.Sum256(b)
	return map[string][]byte{"journal": b, "checksum": sum[:]}, nil
}
func decode(s *core.Secret) (*record, error) {
	var j journal
	b := s.Data["journal"]
	sum := sha256.Sum256(b)
	if s.Type != purpose || s.UID == "" || s.ResourceVersion == "" || s.DeletionTimestamp != nil || len(s.OwnerReferences) > 0 || len(s.Data) != 2 || !bytes.Equal(sum[:], s.Data["checksum"]) || json.Unmarshal(b, &j, json.RejectUnknownMembers(true)) != nil || !j.valid() || s.Name != prefix+j.AppUID || s.Labels[purpose] != j.AppUID || j.UID != "" && j.UID != string(s.UID) {
		return nil, errSync
	}
	return &record{j, s}, nil
}
func (e *Engine) recover(ctx context.Context) (inventory, error) {
	var list meta.PartialObjectMetadataList
	list.SetGroupVersionKind(core.SchemeGroupVersion.WithKind("SecretList"))
	if e.Reader.List(ctx, &list, client.InNamespace(e.Namespace)) != nil {
		return nil, errSync
	}
	db := inventory{}
	for _, m := range list.Items {
		if !strings.HasPrefix(m.Name, prefix) && m.Labels[purpose] == "" {
			continue
		}
		var s core.Secret
		if e.Reader.Get(ctx, client.ObjectKeyFromObject(&m), &s) != nil || s.UID != m.UID {
			return nil, errSync
		}
		r, err := decode(&s)
		if err != nil {
			return nil, err
		}
		db[r.AppUID] = r
	}
	var apps api.NATMappingList
	if e.Reader.List(ctx, &apps) != nil {
		return nil, errSync
	}
	for i := range apps.Items {
		a := &apps.Items[i]
		s := a.Status
		uid := string(a.UID)
		r := db[uid]
		if s.CompletedUID != "" {
			if s.CompletedUID != uid || s.StartedUID != uid || s.StartBinding == "" || a.DeletionTimestamp == nil || s.CompletedDeletion != stamp(a.DeletionTimestamp.Time) || r != nil && (r.Deletion != s.CompletedDeletion || len(r.Entries) > 0 || s.StartBinding != r.binding()) {
				return nil, errSync
			}
			continue
		}
		if s.StartedUID != "" || s.StartBinding != "" {
			if s.StartedUID != uid || r == nil || r.UID == "" || r.binding() != s.StartBinding || r.App != client.ObjectKeyFromObject(a) {
				return nil, errSync
			}
		} else if r != nil && len(r.Entries) > 0 {
			return nil, errSync
		}
	}
	return db, nil
}

// The snapshot RV fences all operations in the journal. Never transplant
// a mutation onto a newer RV, even after a timeout.
func (e *Engine) persist(ctx context.Context, r *record) error {
	data, err := encode(r.journal)
	if err != nil {
		return err
	}
	s := r.secret.DeepCopy()
	s.Data = data
	var got core.Secret
	key := client.ObjectKeyFromObject(s)
	if s.UID == "" {
		_ = e.Writer.Create(ctx, s)
	} else {
		if e.Reader.Get(ctx, key, &got) != nil || got.UID != s.UID || got.ResourceVersion != s.ResourceVersion {
			return errSync
		}
		_ = e.Writer.Update(ctx, s)
	}
	got = core.Secret{}
	if e.Reader.Get(ctx, key, &got) != nil || s.UID != "" && got.UID != s.UID || !bytes.Equal(got.Data["journal"], data["journal"]) {
		return errSync
	}
	if _, err = decode(&got); err != nil {
		return err
	}
	r.secret = &got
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
func newRecord(ns string, a *api.NATMapping, g *api.NATGateway) *record {
	uid := string(a.UID)
	return &record{journal{"", 1, "", uid, g.Name, string(g.UID), connection(g.Spec), client.ObjectKeyFromObject(a), map[string]*responsibility{}}, &core.Secret{ObjectMeta: meta.ObjectMeta{Name: prefix + uid, Namespace: ns, Annotations: map[string]string{purpose: g.Name}, Labels: map[string]string{purpose: uid}}, Type: purpose}}
}

// Keep the internal Secret identity out of the application API. A copy
// at the same name with a different UID cannot satisfy this commitment.
func (r *record) binding() string {
	if r.UID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(r.AppUID + "\x00" + r.UID))
	return hex.EncodeToString(sum[:])
}

func (v *responsibility) risky() bool {
	return v.RiskUnknown || len(v.Risks) > 0 || len(v.Deviations) > 0
}

// Bound growth after write-ahead registration: two version strings, one
// risk set, protocol-enumerated effects, timestamps and journal overhead.
const (
	maxSavedVersion = 256
	maxDetailBytes  = 1024
	resultReserve   = 4096
)

func boundedDetail(detail any) bool {
	data, err := json.Marshal(detail)
	return err == nil && len(data) <= maxDetailBytes
}

func (v *responsibility) mergeRisks(in []gateway.Risk) {
	if len(in) == 0 {
		return
	}
	if len(in) > maxDetailBytes || !boundedDetail(append(v.Risks, in...)) {
		// Never truncate a list and treat the remainder as safe. Require a
		// fresh gateway-wide check before reuse, release or expansion.
		v.RiskUnknown = true
		return
	}
	v.Risks = append(v.Risks, in...)
}
