package controller

import (
	"context"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type publicationReader struct {
	client.Reader
	policyGets, gatewayLists, claimGets, claimLists int
	claim                                           *VIPReservationClaim
	risk                                            api.NATGatewayStatus
	failClaims, failGateways                        bool
}

func (r *publicationReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	switch x := obj.(type) {
	case *core.ConfigMap:
		r.policyGets++
	case *VIPReservationClaim:
		r.claimGets++
		if r.failClaims {
			return errSync
		}
		if r.claim == nil {
			return errors.NewNotFound(claimGV.WithResource("vipreservationclaims").GroupResource(), key.Name)
		}
		*x = *r.claim.DeepCopy()
		return nil
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func (r *publicationReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	switch x := list.(type) {
	case *api.NATGatewayList:
		r.gatewayLists++
		if r.failGateways {
			return errSync
		}
		x.Items = []api.NATGateway{{Status: r.risk}}
		return nil
	case *VIPReservationClaimList:
		r.claimLists++
		return nil
	}
	return r.Reader.List(ctx, list, opts...)
}

func TestPublicationReads(t *testing.T) {
	ctx := t.Context()
	c, r, v := existingMapping()
	reader := &publicationReader{Reader: c.Reader}
	c.Reader, c.writer, c.Controller = reader, &writer{term: "term"}, policySA
	// Two external ports share the same protected endpoint.
	second := r.App.Spec.Mappings[0]
	port := intstr.FromInt(8443)
	second.ExternalPorts = &port
	r.App.Spec.Mappings = append(r.App.Spec.Mappings, second)
	r.Resolve()
	other := r.Choices[1].Options[0]
	id := other.Mapping.MappingID
	c.db["a"].Entries[id] = &responsibility{Candidate: other, Base: "1", Version: "2"}
	c.input.Facts.Decisions[id] = "Allow"
	c.input.Facts.Capabilities.Profiles = []gateway.Profile{{Family: "IPv4", Mode: "DNAT", AddressType: "Static", Protocol: "TCP", MultipleExternalEntries: []string{"Ports"}}}
	c.input.Requests[0], c.input.Old = r, c.db.Prior("edge")
	plans := c.input.Plans()
	status := func(reads *statusReads, request mapping.Request) api.NATMappingStatus {
		facts := reads.collect(ctx, c.Engine, request, plans, c.db)
		return projectStatus(mapping.IndexRequest(request, plans), c.db, c.input.Facts, true, facts)
	}
	reads := statusReads{snap: c.Read(ctx)}
	if got := status(&reads, r); len(got.Mappings) != 2 || got.Mappings[0].Eligible != "True" || got.Mappings[1].Eligible != "True" {
		t.Fatalf("independent status: %v", got.Decisions)
	}
	if reader.policyGets != 2 || reader.gatewayLists != 1 || reader.claimGets+reader.claimLists != 0 {
		t.Fatal("independent publication repeated policy/gateway reads or accessed Claim API")
	}

	c.ClaimAccess = true
	c.claimSynced.Store(true)
	reads = statusReads{snap: c.Read(ctx)}
	for range 2 {
		got := status(&reads, r)
		if got.Decisions[0].Eligible != "True" || got.Decisions[1].Eligible != "True" {
			t.Fatal("a confirmed absence must allow a mixed deployment's independent endpoint")
		}
	}
	if reader.policyGets != 4 || reader.gatewayLists != 2 || reader.claimGets != 1 || reader.claimLists != 1 {
		t.Fatalf("unexpected cumulative policy/gateway/claim/absence reads: %d/%d/%d/%d", reader.policyGets, reader.gatewayLists, reader.claimGets, reader.claimLists)
	}
	c.claimSynced.Store(false)
	if got := status(&reads, r); got.Decisions[0].Reason != "ClaimUnavailable" || got.Decisions[1].Eligible == "True" {
		t.Fatal("cached absence survived a broken watch")
	}
	c.claimSynced.Store(true)
	reader.failClaims = true
	if c.canUseReservation(ctx, v) || reader.claimGets != 2 || reader.gatewayLists != 3 || reader.policyGets != 6 {
		t.Fatal("write check reused publication facts")
	}
	reads = statusReads{snap: c.Read(ctx)}
	if got := status(&reads, r); got.Decisions[0].Reason != "ClaimUnavailable" || got.Decisions[1].Eligible == "True" || reader.claimGets != 3 {
		t.Fatal("failed endpoint read was retried or treated as absence")
	}
}

func TestPublicationRiskAndDisclosure(t *testing.T) {
	c, r, v := existingMapping()
	reader := &publicationReader{Reader: c.Reader}
	c.Reader, c.writer = reader, &writer{term: "term"}
	plans := c.input.Plans()
	check := func(q mapping.Request) api.NATMappingStatus {
		return c.results(t.Context(), q, plans, c.db, c.input.Facts, true)
	}
	denied := r
	denied.Reason = "ReferenceDenied"
	if s := check(denied); len(s.Mappings)+len(s.Decisions) != 0 || reader.gatewayLists != 0 {
		t.Fatal("denied request collected or published endpoint facts")
	}
	reader.failGateways = true
	if check(r).Eligible == "True" {
		t.Fatal("failed gateway list allowed a positive result")
	}
	reader.failGateways = false
	reader.risk.PendingRound, reader.risk.RoundTerm = "pending", "old"
	if check(r).Eligible == "True" {
		t.Fatal("lost pending scope allowed a positive result")
	}
	reader.risk = api.NATGatewayStatus{UnsafeEndpoints: []string{endpointName(v.Candidate)}}
	if check(r).Eligible == "True" {
		t.Fatal("unsafe endpoint allowed a positive result")
	}
}

func TestPublicationRechecksPreparedClaim(t *testing.T) {
	ctx := t.Context()
	c, r, v := existingMapping()
	reader := &publicationReader{Reader: c.Reader}
	c.Reader, c.writer, c.Controller, c.ClaimAccess = reader, &writer{term: "term"}, policySA, true
	c.claimSynced.Store(true)
	v.Reservation, v.Owner.Class, v.Service = "Cooperative", mapping.IncusClass, target(r.App)
	v.initializeReservation(c.Controller, nil)
	v.ReservationUID, v.ReservationGeneration, v.RequestGeneration = "new", 1, 1
	x := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), UID: "new", Generation: 1,
		Annotations: map[string]string{termKey: c.writer.term, purpose: "edge"}, Finalizers: []string{finalizer}}, Spec: v.claimSpec()}
	x.Status = VIPReservationClaimStatus{ObservedGeneration: 1, RequestID: v.RequestID, Result: "Reserved"}
	p := mapping.Plan{Candidate: v.Candidate, Action: mapping.Add, Reason: "PendingProtection", Selected: true, Revision: c.input.Facts.Revision}
	plans := []mapping.Plan{p}
	reads := statusReads{snap: c.Read(ctx)}
	if claim, err := reads.lookup(ctx, c.Engine, p.Candidate); claim != nil || err != nil {
		t.Fatal("expected initial claim absence")
	}
	other := p.Candidate
	other.Mapping.TargetPort++
	if claim, err := reads.lookup(ctx, c.Engine, other); claim != nil || err != nil {
		t.Fatal("expected unrelated claim absence")
	}
	reader.claim = x
	// Exercise the preparation boundary directly. Only the receipt changes
	// after binding, so comparing Claim identity would miss these updates.
	for i, tc := range []struct{ result, reason, eligible string }{
		{"Reserved", "PendingProtection", "True"},
		{"Unknown", "ClaimUnknown", "Unknown"},
		{"Rejected", "ClaimRejected", "False"},
		{"Invalidated", "ClaimInvalidated", "False"},
	} {
		reads.forget(p.Candidate)
		x.Status.Result = tc.result
		for range 2 {
			facts := reads.collect(ctx, c.Engine, r, plans, c.db)
			status := projectStatus(mapping.IndexRequest(r, plans), c.db, c.input.Facts, true, facts)
			if status.Eligible != tc.eligible || status.Decisions[0].Reason != tc.reason || reader.claimGets != i+3 {
				t.Fatalf("stale or redundant %s observation, reads=%d status=%v", tc.result, reader.claimGets, status.Decisions)
			}
		}
		if claim, err := reads.lookup(ctx, c.Engine, other); claim != nil || err != nil || reader.claimGets != i+3 {
			t.Fatal("preparation invalidated an unrelated endpoint")
		}
	}
}
