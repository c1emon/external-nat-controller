package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"

	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const prefix = "external-nat-mapping-"
const purpose = claim.MappingAnnotation
const journalFormat = 3

// A retry has a new dispatch round for writer isolation but still
// belongs to its original lost Restore batch, even when split.
type restoreOrigin struct{ Term, Round string }

type operation struct {
	Provisional                                        map[string]*provisionalEvidence `json:",omitempty"`
	RestoreOrigin                                      *restoreOrigin                  `json:",omitempty"`
	IsolatedBy                                         string                          `json:",omitempty"`
	Rechecked                                          bool                            `json:",omitzero"`
	ID, Term, Round, Kind, Expected, Outcome, Revision string
	Pending                                            bool
	Effects                                            []string
	RetryAfter                                         time.Time
}

type responsibility struct {
	// If the full dynamic observation would crowd out cleanup, retain a
	// conservative invalidation time until all attempts can be rechecked.
	// A non-nil zero time records overflow without a prior negative timestamp.
	EvidenceGap            *time.Time      `json:",omitempty"`
	CompleteThrough        string          `json:",omitempty"`
	CompactedExits         []compactedExit `json:",omitempty"`
	ModeChanged            bool            `json:",omitzero"`
	Unscoped               bool            `json:",omitzero"`
	Review                 *cleanupReview  `json:",omitempty"`
	RiskUnknown            bool
	ScopedRisk             []string `json:",omitempty"`
	RetryAfter             time.Time
	Rejection              string
	Phase, EndpointVersion string
	Deviations             []gateway.Deviation
	CreateOp               *operation
	Requester              string `json:",omitempty"`
	Handoff                string `json:",omitempty"`
	RequestGeneration      int64  `json:",omitzero"`
	WaitingRenewal         bool   `json:",omitzero"`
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
	Join                                         string `json:",omitempty"`
	Deletion                                     string
	Format                                       int
	UID, AppUID, Gateway, GatewayUID, Connection string
	App                                          client.ObjectKey
	Entries                                      map[string]*responsibility
}

type record struct {
	journal
	secret  *core.Secret
	sources map[string]string
}

type inventory map[string]*record

func (v *responsibility) intent() mapping.Intent {
	return mapping.Intent{Mapping: v.Mapping, BaseRevision: v.Base, MappingVersion: v.Version}
}

func (v *responsibility) prior() mapping.Prior {
	i := v.intent()
	e, _ := v.restoreEvidence()
	return mapping.Prior{Pending: v.Op != nil && v.Op.Pending, ReservationUID: v.ReservationUID, Candidate: v.Candidate, Intent: i, Evidence: e, Cleaning: v.Cleaning}
}

func (db inventory) Prior(name string) (p []mapping.Prior) {
	for _, r := range db {
		if r.Gateway == name {
			for id, v := range r.Entries {
				if !v.Withdrawn && (v.Version != "" || v.Op != nil && v.Op.Pending) {
					prior := v.prior()
					prior.Source = r.sources[id]
					p = append(p, prior)
				}
			}
		}
	}
	return
}

func validJournalCandidate(id string, c mapping.Candidate) bool {
	m := c.Mapping
	dnat := m.Mode == "DNAT" && (m.AddressType == "Static" || m.AddressType == "Dynamic") && c.Group != "" &&
		(m.Family == "IPv4" || m.Family == "IPv6")
	direct := m.Mode == "Firewall" && m.AddressType == "Direct" && c.Group == "" && m.Family == "IPv6"
	if c.PortError || !dnat && !direct || m.Protocol != "TCP" && m.Protocol != "UDP" {
		return false
	}
	// Identify checks the owner's group identity and wire invariants before
	// normalization. The journal itself must already be canonical.
	canonical, err := mapping.Identify(c.Owner, m)
	return err == nil && id == canonical.MappingID && id == m.MappingID &&
		canonical.TargetAddress == m.TargetAddress && canonical.ExternalAddress == m.ExternalAddress
}

func (j journal) valid() bool {
	if j.Format != journalFormat || j.AppUID == "" || j.App.Name == "" || j.App.Namespace == "" ||
		j.Gateway == "" || j.GatewayUID == "" || j.Connection == "" || j.Entries == nil ||
		j.UID == "" && len(j.Entries) > 0 {
		return false
	}
	for id, v := range j.Entries {
		if v == nil || v.Owner.MappingUID != j.AppUID || v.Owner.GatewayUID != j.GatewayUID ||
			v.Generation < 1 || v.Policy == "" || v.Service.Name == "" || v.Service.Namespace == "" ||
			v.Reservation != "Independent" && v.Reservation != "Cooperative" || !validJournalCandidate(id, v.Candidate) {
			return false
		}
		if v.Version != "" && (!gateway.ValidVersion(v.Base) || !gateway.ValidVersion(v.Version) || gateway.Compare(v.Version, v.Base) <= 0) ||
			(v.Withdrawn || v.ModeChanged) && !v.Cleaning {
			return false
		}
		if v.EvidenceGap != nil && (v.Mapping.AddressType != "Dynamic" || v.Version == "" || v.Withdrawn) {
			return false
		}
		if v.CompleteThrough != "" && (v.Mapping.AddressType != "Dynamic" || v.Version == "" ||
			!gateway.ValidVersion(v.CompleteThrough) || gateway.Compare(v.CompleteThrough, v.Version) < 0 ||
			gateway.Compare(v.CompleteThrough, v.EndpointVersion) > 0) {
			return false
		}
		if v.Mapping.AddressType == "Dynamic" {
			if !v.validEndpointVersion() {
				return false
			}
			for _, h := range v.History {
				if gateway.Compare(h.EndpointVersion, v.EndpointVersion) > 0 {
					return false
				}
			}
		}
		// This is a historical election, not authority to renew. A new risk,
		// mode change, staged renewal or deletion can still arrive afterwards.
		if v.WaitingRenewal && (v.Reservation != "Cooperative" || v.Intent != "Reserve" || !v.claimSpec().ValidTarget() ||
			v.Creating || !v.Invalidated || !v.Withdrawn || v.ReservationUID == "" || v.RequestGeneration <= 0 ||
			!v.requestBound() && v.ReservationGeneration != v.RequestGeneration+1) {
			return false
		}
		if _, ok := v.restoreEvidence(); !ok {
			return false
		}
		for _, op := range []*operation{v.Op, v.CreateOp} {
			if op != nil && len(op.Provisional) > 0 && !v.validProvisional(op) {
				return false
			}
			if op != nil && op.RestoreOrigin != nil && (op.Kind != "Restore" || !op.Rechecked || op.RestoreOrigin.Term == "" || op.RestoreOrigin.Round == "") {
				return false
			}
		}
		if o := v.Op; o != nil && (o.ID == "" || o.Term == "" || o.Round == "" ||
			o.Kind != "Create" && o.Kind != "Delete" && (o.Kind != "Restore" || v.Version == "") ||
			!gateway.ValidVersion(o.Expected) || !gateway.ValidVersion(v.Base)) {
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
	if s.Type != purpose || s.UID == "" || s.ResourceVersion == "" || s.DeletionTimestamp != nil || len(s.OwnerReferences) > 0 {
		return nil, errSync
	}
	if len(s.Data) != 2 || !bytes.Equal(sum[:], s.Data["checksum"]) {
		return nil, errSync
	}
	if json.Unmarshal(b, &j, json.RejectUnknownMembers(true)) != nil || !j.valid() {
		return nil, errSync
	}
	if s.Name != prefix+j.AppUID || s.Labels[purpose] != j.AppUID || j.UID != "" && j.UID != string(s.UID) {
		return nil, errSync
	}
	r := &record{journal: j, secret: s}
	r.loadSources()
	return r, nil
}

func newRecord(ns string, a *api.NATMapping, g *api.NATGateway) *record {
	uid := string(a.UID)
	return &record{
		journal: journal{Format: journalFormat, AppUID: uid, Gateway: g.Name, GatewayUID: string(g.UID), Connection: connection(g.Spec),
			App: client.ObjectKeyFromObject(a), Entries: map[string]*responsibility{}},
		secret: &core.Secret{ObjectMeta: meta.ObjectMeta{Name: prefix + uid, Namespace: ns,
			Annotations: map[string]string{purpose: g.Name}, Labels: map[string]string{purpose: uid}}, Type: purpose},
	}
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
