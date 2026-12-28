package controller

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Formats 1 and 2 use the same flat entry schema. In particular, adding
// fields to a candidate must not silently change the recovery contract.
type journalEntry struct {
	// A non-nil zero time records overflow without a prior negative timestamp.
	EvidenceGap                       *time.Time      `json:",omitempty"` // format 3 only
	CompleteThrough                   string          `json:",omitempty"`
	CompactedExits                    []compactedExit `json:",omitempty"`
	ModeChanged                       bool            `json:",omitempty"`
	Unscoped                          bool            `json:",omitempty"`
	Review                            *cleanupReview  `json:",omitempty"`
	RiskUnknown                       bool
	ScopedRisk                        []string `json:",omitempty"`
	RetryAfter                        time.Time
	Rejection                         string
	Phase, EndpointVersion            string
	Deviations                        []gateway.Deviation
	CreateOp                          *operation
	Requester                         string `json:",omitempty"`
	Handoff                           string `json:",omitempty"`
	RequestGeneration                 int64  `json:",omitempty"`
	WaitingRenewal                    bool   `json:",omitzero"`
	RenewID                           string
	Creating, Invalidated             bool
	Owner                             mapping.Owner
	Mapping                           gateway.Mapping
	PortError                         bool
	Reservation                       string
	Group                             api.GroupName
	Source                            string `json:",omitempty"` // legacy, read only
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

func (v *responsibility) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, journalEntry{
		EvidenceGap: v.EvidenceGap, CompleteThrough: v.CompleteThrough, CompactedExits: v.CompactedExits,
		ModeChanged: v.ModeChanged, Unscoped: v.Unscoped, Review: v.Review, RiskUnknown: v.RiskUnknown, ScopedRisk: v.ScopedRisk,
		RetryAfter: v.RetryAfter, Rejection: v.Rejection, Phase: v.Phase, EndpointVersion: v.EndpointVersion,
		Deviations: v.Deviations, CreateOp: v.CreateOp, Requester: v.Requester, Handoff: v.Handoff,
		RequestGeneration: v.RequestGeneration, WaitingRenewal: v.WaitingRenewal, RenewID: v.RenewID,
		Creating: v.Creating, Invalidated: v.Invalidated,
		Owner: v.Owner, Mapping: v.Mapping, PortError: v.PortError, Reservation: v.Reservation, Group: v.Group,
		Service: v.Service, Generation: v.Generation, Policy: v.Policy, Base: v.Base, Version: v.Version,
		RequestID: v.RequestID, ReservationUID: v.ReservationUID, Intent: v.Intent, ReservationGeneration: v.ReservationGeneration,
		Cleaning: v.Cleaning, Withdrawn: v.Withdrawn, Op: v.Op, History: v.History, Risks: v.Risks,
	})
}

func readEntry(dec *jsontext.Decoder, v *responsibility, sources map[string]string) error {
	var e journalEntry
	if err := json.UnmarshalDecode(dec, &e, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	*v = responsibility{
		EvidenceGap: e.EvidenceGap, CompleteThrough: e.CompleteThrough, CompactedExits: e.CompactedExits,
		ModeChanged: e.ModeChanged, Unscoped: e.Unscoped, Review: e.Review, RiskUnknown: e.RiskUnknown, ScopedRisk: e.ScopedRisk,
		RetryAfter: e.RetryAfter, Rejection: e.Rejection, Phase: e.Phase, EndpointVersion: e.EndpointVersion,
		Deviations: e.Deviations, CreateOp: e.CreateOp, Requester: e.Requester, Handoff: e.Handoff,
		RequestGeneration: e.RequestGeneration, WaitingRenewal: e.WaitingRenewal, RenewID: e.RenewID,
		Creating: e.Creating, Invalidated: e.Invalidated,
		Candidate: mapping.Candidate{Owner: e.Owner, Mapping: e.Mapping, PortError: e.PortError, Reservation: e.Reservation, Group: e.Group},
		Service:   e.Service, Generation: e.Generation, Policy: e.Policy, Base: e.Base, Version: e.Version,
		RequestID: e.RequestID, ReservationUID: e.ReservationUID, Intent: e.Intent, ReservationGeneration: e.ReservationGeneration,
		Cleaning: e.Cleaning, Withdrawn: e.Withdrawn, Op: e.Op, History: e.History, Risks: e.Risks,
	}
	if e.Source != "" {
		sources[e.Mapping.MappingID] = e.Source
	}
	return nil
}
