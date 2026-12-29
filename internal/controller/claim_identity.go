package controller

import (
	"strings"

	"external-nat.clemon.icu/controller/internal/claim"
)

func (v *responsibility) claimSpec() claim.VIPReservationClaimSpec {
	return claim.VIPReservationClaimSpec{
		ServiceRef: &claim.ClaimReference{Name: v.Service.Name, Namespace: v.Service.Namespace, UID: v.Owner.ServiceUID},
		Requester:  v.Requester, RequireAllocated: true, ReleasePolicy: "Explicit", LoadBalancerClass: v.Owner.Class,
		VIP: v.Mapping.TargetAddress, Protocol: v.Mapping.Protocol, ServicePort: int32(v.Mapping.TargetPort),
		RequestID: v.RequestID, Intent: v.Intent,
	}
}

func (e *Engine) ownsClaim(x *claim.VIPReservationClaim) bool {
	return e.ClaimAccess && claim.BelongsTo(x, e.Controller)
}

func (v *responsibility) requestBound() bool {
	return v.RequestGeneration > 0 && v.RequestGeneration == v.ReservationGeneration
}

func onlyClaimFinalizer(x *claim.VIPReservationClaim) bool {
	return x != nil && len(x.Finalizers) == 1 && hasNATFinalizer(x)
}

func claimConfirmed(x *claim.VIPReservationClaim, result string) bool {
	return result != "" && x.CurrentResult() == result
}

func (v *responsibility) matchesClaim(x *claim.VIPReservationClaim) bool {
	if !onlyClaimFinalizer(x) || v.RequestGeneration <= 0 || v.ReservationGeneration != x.Generation {
		return false
	}
	deleting := x.DeletionTimestamp != nil && v.RequestGeneration+1 == x.Generation
	return (v.requestBound() || deleting) && v.ReservationUID != "" && v.ReservationUID == string(x.UID) &&
		x.Name == endpointName(v.Candidate) && v.claimSpec().Equal(x.Spec)
}

// Only for correlating our exact spec update. A concurrent deletion can
// advance generation once more. LB status still requires the exact generation.
func (v *responsibility) nextGeneration(x *claim.VIPReservationClaim) bool {
	return x.Generation == v.ReservationGeneration+1 ||
		x.DeletionTimestamp != nil && x.Generation == v.ReservationGeneration+2
}

func releasing(x *claim.VIPReservationClaim) bool { _, ok := x.Annotations[releaseKey]; return ok }

func releaseID(x *claim.VIPReservationClaim) string {
	parts := strings.Split(x.Annotations[releaseKey], "/")
	if len(parts) != 3 || parts[0] != string(x.UID) || parts[1] == "" || parts[2] == "" || parts[1] == parts[2] {
		return ""
	}
	if x.Spec.Intent == "Reserve" && parts[1] != string(x.Spec.RequestID) || x.Spec.Intent == "Release" && parts[2] != string(x.Spec.RequestID) {
		return ""
	}
	return parts[2]
}

func (v *responsibility) handedOff(x *claim.VIPReservationClaim, gateway string) bool {
	spec := v.claimSpec()
	spec.Intent = "Release"
	spec.RequestID = releaseID(x)
	return v.RequestGeneration > 0 && spec.RequestID != "" && spec.Equal(x.Spec) && string(x.UID) == v.ReservationUID &&
		x.Annotations[purpose] == gateway && v.nextGeneration(x) && onlyClaimFinalizer(x) &&
		strings.HasPrefix(x.Annotations[releaseKey], v.ReservationUID+"/"+v.RequestID+"/")
}
