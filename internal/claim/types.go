// Package claim defines the consumer projection of the LB v0.4.0 Claim API.
// It registers foreign objects separately from the NAT CRDs and never writes status.
package claim

import (
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var GroupVersion = schema.GroupVersion{Group: "incus-lb.clemon.icu", Version: "v1alpha1"}

func AddToScheme(s *runtime.Scheme) {
	s.AddKnownTypes(GroupVersion, &VIPReservationClaim{}, &VIPReservationClaimList{})
	meta.AddToGroupVersion(s, GroupVersion)
}

type ClaimReference struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}
type VIPReservationClaimSpec struct {
	ServiceRef        *ClaimReference `json:"serviceRef"`
	Requester         string          `json:"requester"`
	VIP               string          `json:"vip"`
	Protocol          string          `json:"protocol"`
	ServicePort       int32           `json:"servicePort"`
	LoadBalancerClass string          `json:"loadBalancerClass"`
	RequireAllocated  bool            `json:"requireAllocated"`
	ReleasePolicy     string          `json:"releasePolicy"`
	Intent            string          `json:"intent"`
	RequestID         string          `json:"requestID"`
}

func (s VIPReservationClaimSpec) Equal(other VIPReservationClaimSpec) bool {
	if s.ServiceRef == nil || other.ServiceRef == nil || *s.ServiceRef != *other.ServiceRef {
		return false
	}
	s.ServiceRef, other.ServiceRef = nil, nil
	return s == other
}

type VIPReservationClaimStatus struct {
	ObservedGeneration int64  `json:"observedGeneration"`
	RequestID          string `json:"requestID"`
	Result             string `json:"result"`
	Reason             string `json:"reason,omitempty"`
}
type VIPReservationClaim struct {
	meta.TypeMeta   `json:",inline"`
	meta.ObjectMeta `json:"metadata,omitempty"`
	Spec            VIPReservationClaimSpec   `json:"spec"`
	Status          VIPReservationClaimStatus `json:"status,omitzero"`
}
type VIPReservationClaimList struct {
	meta.TypeMeta `json:",inline"`
	meta.ListMeta `json:"metadata,omitempty"`
	Items         []VIPReservationClaim `json:"items"`
}

func (x *VIPReservationClaim) DeepCopy() *VIPReservationClaim {
	y := *x
	x.ObjectMeta.DeepCopyInto(&y.ObjectMeta)
	if x.Spec.ServiceRef != nil {
		r := *x.Spec.ServiceRef
		y.Spec.ServiceRef = &r
	}
	return &y
}
func (x *VIPReservationClaim) DeepCopyObject() runtime.Object { return x.DeepCopy() }
func (l *VIPReservationClaimList) DeepCopyObject() runtime.Object {
	out := *l
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	out.Items = make([]VIPReservationClaim, len(l.Items))
	for i := range l.Items {
		out.Items[i] = *l.Items[i].DeepCopy()
	}
	return &out
}
