package controller

import (
	"strings"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func (v *responsibility) claimSpec() VIPReservationClaimSpec {
	return VIPReservationClaimSpec{
		ServiceRef: &ClaimReference{Name: v.Service.Name, Namespace: v.Service.Namespace, UID: v.Owner.ServiceUID},
		Requester:  v.Requester, RequireAllocated: true, ReleasePolicy: "Explicit", LoadBalancerClass: v.Owner.Class,
		VIP: v.Mapping.TargetAddress, Protocol: v.Mapping.Protocol, ServicePort: int32(v.Mapping.TargetPort),
		RequestID: v.RequestID, Intent: v.Intent,
	}
}

func (s VIPReservationClaimSpec) validTarget() bool {
	ip := gateway.ParseAddress(s.VIP)
	return ip.IsValid() && ip.String() == s.VIP && (s.Protocol == "TCP" || s.Protocol == "UDP") && s.ServicePort > 0 && s.ServicePort <= 65535 &&
		s.LoadBalancerClass == mapping.IncusClass && s.RequireAllocated && s.ReleasePolicy == "Explicit" &&
		s.ServiceRef != nil && s.ServiceRef.Namespace != "" && s.ServiceRef.Name != "" && s.ServiceRef.UID != "" && s.Requester != "" && s.RequestID != ""
}

func (e *Engine) ownsClaim(x *VIPReservationClaim) bool {
	return e.ClaimAccess && ClaimBelongsTo(x, e.Controller)
}

// ClaimBelongsTo checks a stored claim's identity without granting access
// or interpreting the load balancer's receipt.
func ClaimBelongsTo(x *VIPReservationClaim, requester string) bool {
	s := Store{Controller: requester}
	if x == nil || !s.validController() || x.Spec.Requester != requester || !x.Spec.validTarget() ||
		x.UID == "" || x.Generation < 1 || x.Annotations[termKey] == "" || x.Annotations[purpose] == "" {
		return false
	}
	m := gateway.Mapping{TargetAddress: x.Spec.VIP, Protocol: x.Spec.Protocol, TargetPort: uint16(x.Spec.ServicePort)}
	return x.Name == endpointName(mapping.Candidate{Mapping: m})
}

func (v *responsibility) requestBound() bool {
	return v.RequestGeneration > 0 && v.RequestGeneration == v.ReservationGeneration
}

func (x *VIPReservationClaim) hasOnlyNATFinalizer() bool {
	return x != nil && len(x.Finalizers) == 1 && hasNATFinalizer(x)
}

func claimConfirmed(x *VIPReservationClaim, result string) bool {
	intent := "Reserve"
	if result == "Released" {
		intent = "Release"
	}
	return x != nil && x.UID != "" && x.Generation > 0 && x.Spec.Intent == intent &&
		x.Status.ObservedGeneration == x.Generation && x.Status.RequestID != "" &&
		x.Status.RequestID == x.Spec.RequestID && x.Status.Result == result
}

func (v *responsibility) matchesClaim(x *VIPReservationClaim) bool {
	if !x.hasOnlyNATFinalizer() || v.RequestGeneration <= 0 || v.ReservationGeneration != x.Generation {
		return false
	}
	deleting := x.DeletionTimestamp != nil && v.RequestGeneration+1 == x.Generation
	return (v.requestBound() || deleting) && v.ReservationUID != "" && v.ReservationUID == string(x.UID) &&
		x.Name == endpointName(v.Candidate) && v.claimSpec().equal(x.Spec)
}

// Only for correlating our exact spec update. A concurrent deletion can
// advance generation once more. LB status still requires the exact generation.
func (v *responsibility) nextGeneration(x *VIPReservationClaim) bool {
	return x.Generation == v.ReservationGeneration+1 ||
		x.DeletionTimestamp != nil && x.Generation == v.ReservationGeneration+2
}

func releasing(x *VIPReservationClaim) bool { _, ok := x.Annotations[releaseKey]; return ok }

func releaseID(x *VIPReservationClaim) string {
	parts := strings.Split(x.Annotations[releaseKey], "/")
	if len(parts) != 3 || parts[0] != string(x.UID) || parts[1] == "" || parts[2] == "" || parts[1] == parts[2] {
		return ""
	}
	if x.Spec.Intent == "Reserve" && parts[1] != string(x.Spec.RequestID) || x.Spec.Intent == "Release" && parts[2] != string(x.Spec.RequestID) {
		return ""
	}
	return parts[2]
}

func (v *responsibility) handedOff(x *VIPReservationClaim, gateway string) bool {
	spec := v.claimSpec()
	spec.Intent = "Release"
	spec.RequestID = releaseID(x)
	return v.RequestGeneration > 0 && spec.RequestID != "" && spec.equal(x.Spec) && string(x.UID) == v.ReservationUID &&
		x.Annotations[purpose] == gateway && v.nextGeneration(x) && x.hasOnlyNATFinalizer() &&
		strings.HasPrefix(x.Annotations[releaseKey], v.ReservationUID+"/"+v.RequestID+"/")
}
