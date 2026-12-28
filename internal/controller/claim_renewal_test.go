package controller

import (
	"slices"
	"testing"

	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func invalidatedReference() (*cycle, mapping.Request, *responsibility) {
	c, q, v := existingMapping()
	r := c.db[v.Owner.MappingUID]
	r.UID = "journal"
	r.secret = &core.Secret{ObjectMeta: meta.ObjectMeta{UID: "journal"}}
	q.App.Finalizers, q.App.Status.StartBinding = []string{finalizer}, r.binding()
	c.batch.Name = r.Gateway
	c.snap = Snapshot{Current: true, Policy: mapping.ParsePolicy(mixedPolicy)}
	v.Service, v.Reservation, v.Owner.Class = target(q.App), "Cooperative", mapping.IncusClass
	q.Service.Spec.LoadBalancerClass = &v.Owner.Class
	v.initializeReservation(policySA, nil)
	v.ReservationUID, v.RequestGeneration, v.ReservationGeneration = "claim", 1, 1
	v.invalidateReservation()
	v.Withdrawn = true
	v.Base, v.Version = "", ""
	return c, q, v
}

func TestRenewalDemandAfterWithdrawal(t *testing.T) {
	c, q, v := invalidatedReference()
	r := c.db[v.Owner.MappingUID]
	if v.canExitOffline(c.input, q) {
		t.Fatal("lost the surviving reference without a management round")
	}
	if c.renewalDemand(t.Context(), r, v, mapping.Facts{}, nil) != holdReference {
		t.Fatal("missing selection and unreadable Claim cannot prove withdrawal")
	}
	f := c.input.Facts
	f.Decisions[v.Mapping.MappingID] = "Deny"
	if c.renewalDemand(t.Context(), r, v, f, nil) != yieldReference {
		t.Fatal("definitive denial kept demand")
	}

	// Both references survive the reduction. A freeze prevents device writes
	// but leaves the underlying selection available for the election.
	other := *v
	other.Mapping.MappingID, other.Mapping.ExternalPort = "0", v.Mapping.ExternalPort+1
	r.Entries[other.Mapping.MappingID] = &other
	c.input.Requests[0].Choices = []mapping.Choice{{Options: []mapping.Candidate{v.Candidate}}, {Options: []mapping.Candidate{other.Candidate}}}
	c.input.Gateway.Status.Frozen = []string{"*"}
	f.Decisions[v.Mapping.MappingID], f.Decisions[other.Mapping.MappingID] = "Allow", "Allow"
	for range 2 {
		receivers := c.renewalReceivers(f)
		if len(receivers) != 1 || c.renewalDemand(t.Context(), r, &other, f, receivers) != carryRenewal ||
			c.renewalDemand(t.Context(), r, v, f, receivers) != yieldReference {
			t.Fatal("election depended on plan order or device write eligibility")
		}
		slices.Reverse(c.input.Requests[0].Choices)
	}
	other.Op = &operation{Pending: true}
	if c.renewalReceivers(f)[endpointName(v.Candidate)] != v {
		t.Fatal("pending entry elected")
	}
	now := meta.Now()
	q.App.DeletionTimestamp = &now
	if !v.canExitOffline(c.input, q) || other.canExitOffline(c.input, q) {
		t.Fatal("offline cancellation requires withdrawal and no device history")
	}
}

func TestOfflineInvalidationNeedsWithdrawal(t *testing.T) {
	c, q, v := invalidatedReference()
	q.Service, q.Reason = nil, "ServiceUnknown"
	if v.canExitOffline(c.input, q) {
		t.Fatal("an unreadable Service cannot prove withdrawal")
	}
	q.App.Spec.Mappings[0].ExternalPorts = nil
	if !v.canExitOffline(c.input, q) {
		t.Fatal("the old translated port is no longer requested")
	}
	v.RiskUnknown = true
	if v.canExitOffline(c.input, q) {
		t.Fatal("withdrawal bypassed unresolved device risk")
	}
}

func TestRenewalWaiterOrder(t *testing.T) {
	cycle, _, v := invalidatedReference()
	r := cycle.db[v.Owner.MappingUID]
	peer := *v
	peer.Mapping.MappingID = "peer"
	shared := func(demand renewalDemand) claimExit {
		return cycle.decideClaimExit(t.Context(), cycle.db, r, v, []*responsibility{&peer}, demand)
	}
	if shared(carryRenewal).action != recordWait || v.WaitingRenewal {
		t.Fatal("deciding to wait should not mutate the journal")
	}
	v.WaitingRenewal = true
	if shared(carryRenewal).action != waitForClaim || shared(yieldReference).receiver != &peer {
		t.Fatal("a waiter must retain its demand until withdrawn or a receiver is verified")
	}
	v.Mapping.MappingID = "b"
	a, c, unsafe := *v, *v, *v
	a.Mapping.MappingID, c.Mapping.MappingID = "a", "c"
	unsafe.Mapping.MappingID, unsafe.RiskUnknown = "0", true
	peers := []*responsibility{&c, &unsafe, &a}
	if !slices.Equal(v.waitingReceivers(peers), []*responsibility{&a}) {
		t.Fatal("late waiters must yield only to an earlier eligible waiter")
	}
	v.WaitingRenewal = false
	if !slices.Equal(v.waitingReceivers(peers), []*responsibility{&a, &c}) {
		t.Fatal("a new receiver must prefer eligible waiters in mapping ID order")
	}
}

func TestLastClaimDecision(t *testing.T) {
	_, _, v := invalidatedReference()
	v.WaitingRenewal = true
	x := &VIPReservationClaim{
		ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), UID: "claim", Generation: 1, Finalizers: []string{finalizer},
			Annotations: map[string]string{purpose: "edge", termKey: "term"}},
		Spec: v.claimSpec(), Status: VIPReservationClaimStatus{RequestID: v.RequestID, ObservedGeneration: 1, Result: "Unknown"},
	}
	check := func(demand renewalDemand, want claimExitAction) {
		t.Helper()
		if got := v.lastClaimAction(x, "edge", "term", demand); got != want {
			t.Fatalf("got action %d, want %d", got, want)
		}
	}
	check(carryRenewal, waitForClaim)
	x.Status.Result = "Invalidated"
	check(carryRenewal, renewReserve)
	check(yieldReference, releaseReserve)
	x.Annotations[releaseKey] = "claim/" + v.RequestID + "/release"
	check(carryRenewal, releaseReserve)
	x.Annotations[termKey] = "old"
	check(carryRenewal, takeOverRelease)
	x.Annotations[termKey] = "term"
	x.Generation++
	x.Spec.Intent, x.Spec.RequestID = "Release", "release"
	check(carryRenewal, completeHandoff)
	x.UID = "successor"
	check(yieldReference, waitForClaim)
	x = nil
	check(yieldReference, waitForClaim)
}
