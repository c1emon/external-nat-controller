package controller

import (
	"context"
	"log/slog"

	"external-nat.clemon.icu/controller/internal/mapping"

	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Consumer projection of incus-lb-controller 08623d9. Never write status.
// Register outside the NAT API so controller-gen cannot publish a foreign CRD.
var claimGV = schema.GroupVersion{Group: "incus-lb.clemon.icu", Version: "v1alpha1"}

const unstarted = "incus-lb.clemon.icu/unstarted"
const claimPrefix = "ext-nat-"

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

func (s VIPReservationClaimSpec) equal(other VIPReservationClaimSpec) bool {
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

func (e *Engine) lookupClaim(ctx context.Context, c mapping.Candidate) (*VIPReservationClaim, error) {
	if !e.ClaimAccess {
		if c.Reservation == "Independent" {
			return nil, nil
		}
		return nil, errSync
	}
	if !e.watchReady() {
		return nil, errSync
	}
	return e.readClaim(ctx, endpointName(c))
}

// A failed watch must not hide a readable invalidation. Only refreshClaims may
// bypass the watch barrier, never admission, renewal or release.
func (e *Engine) readClaim(ctx context.Context, name string) (*VIPReservationClaim, error) {
	if !e.ClaimAccess {
		return nil, errSync
	}
	var x VIPReservationClaim
	err := e.Reader.Get(ctx, client.ObjectKey{Name: name}, &x)
	if errors.IsNotFound(err) {
		// A missing resource route can also be a 404.
		var list VIPReservationClaimList
		if e.Reader.List(ctx, &list, client.MatchingFields{"metadata.name": name}) != nil || len(list.Items) != 0 {
			return nil, errSync
		}
		return nil, nil
	}
	if err != nil {
		return nil, errSync
	}
	return &x, nil
}

// A nil result only means the writer can continue. Never authorize an
// effect from this call. Require a fresh read of the requested change.
func (e *Engine) tryClaimUpdate(ctx context.Context, x *VIPReservationClaim, operation string) error {
	if !e.writer.check(ctx) {
		return errSync
	}
	if err := e.Writer.Update(ctx, x.DeepCopy()); err != nil {
		slog.Warn("Claim update requires verification", "claim", x.Name, "operation", operation, "failure", claimFailure(err))
		if !e.writer.check(ctx) {
			return errSync
		}
	}
	return nil
}

// Do not expose admission messages or API response bodies.
func claimFailure(err error) string {
	switch {
	case errors.IsForbidden(err), errors.IsUnauthorized(err):
		return "access-denied"
	case errors.IsConflict(err):
		return "conflict"
	case errors.IsInvalid(err):
		return "invalid"
	case errors.IsNotFound(err):
		return "not-found"
	default:
		return "unavailable"
	}
}
