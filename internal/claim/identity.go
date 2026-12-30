package claim

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	Prefix            = "ext-nat-"
	TermAnnotation    = "external-nat.clemon.icu/term"
	MappingAnnotation = "external-nat.clemon.icu/mapping"
)

func Name(address, protocol string, port uint16) string {
	b := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", address, protocol, port)))
	return fmt.Sprintf(Prefix+"%x", b[:28])
}

func ValidRequester(user string) bool {
	sa, found := strings.CutPrefix(user, "system:serviceaccount:")
	ns, name, ok := strings.Cut(sa, ":")
	return found && ok && len(validation.IsDNS1123Label(ns)) == 0 && len(validation.IsDNS1123Subdomain(name)) == 0
}

func (s VIPReservationClaimSpec) ValidTarget() bool {
	ip := gateway.ParseAddress(s.VIP)
	return ip.IsValid() && ip.String() == s.VIP && (s.Protocol == "TCP" || s.Protocol == "UDP") && s.ServicePort > 0 && s.ServicePort <= 65535 &&
		s.LoadBalancerClass == mapping.IncusClass && s.RequireAllocated && s.ReleasePolicy == "Explicit" &&
		s.ServiceRef != nil && s.ServiceRef.Namespace != "" && s.ServiceRef.Name != "" && s.ServiceRef.UID != "" && s.Requester != "" && s.RequestID != ""
}

// BlocksDrain includes incomplete, deleting and foreign-prefixed objects.
// Unlike BelongsTo it must not require a valid target or receipt.
func BlocksDrain(x *VIPReservationClaim, requester string) bool {
	return strings.HasPrefix(x.Name, Prefix) || x.Spec.Requester == requester
}

// BelongsTo recognizes a stored claim without granting permission to use it.
func BelongsTo(x *VIPReservationClaim, requester string) bool {
	if x == nil || !ValidRequester(requester) || x.Spec.Requester != requester || !x.Spec.ValidTarget() ||
		x.UID == "" || x.Generation < 1 || x.Annotations[TermAnnotation] == "" || x.Annotations[MappingAnnotation] == "" {
		return false
	}
	return x.Name == Name(x.Spec.VIP, x.Spec.Protocol, uint16(x.Spec.ServicePort))
}

// CurrentResult returns an empty string for an absent or stale LB receipt.
// Ownership, journal binding, deletion and finalizers are separate writer checks.
func (x *VIPReservationClaim) CurrentResult() string {
	if x == nil || x.UID == "" || x.Generation < 1 || x.Status.ObservedGeneration != x.Generation ||
		x.Spec.RequestID == "" || x.Status.RequestID != x.Spec.RequestID {
		return ""
	}
	switch x.Spec.Intent {
	case "Reserve":
		if x.Status.Result == "Released" {
			return ""
		}
	case "Release":
		if x.Status.Result == "Reserved" || x.Status.Result == "Invalidated" {
			return ""
		}
	default:
		return ""
	}
	return x.Status.Result
}
