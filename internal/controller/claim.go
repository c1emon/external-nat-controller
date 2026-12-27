package controller

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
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

// Keep this watch out of the manager's cache readiness barrier. A broken
// Claim API must not prevent startup, webhook service or safe withdrawal.
func watchClaims(m ctrl.Manager, synced *atomic.Bool, user string) (<-chan event.GenericEvent, error) {
	c, err := client.NewWithWatch(m.GetConfig(), client.Options{Scheme: m.GetScheme()})
	if err != nil {
		return nil, err
	}
	ch := make(chan event.GenericEvent, 1)
	wake := func() {
		select {
		case ch <- event.GenericEvent{Object: &VIPReservationClaim{}}:
		default:
		}
	}
	run := func(ctx context.Context) {
		var list VIPReservationClaimList
		if c.List(ctx, &list) != nil {
			return
		}
		w, err := c.Watch(ctx, &VIPReservationClaimList{}, &client.ListOptions{Raw: &meta.ListOptions{ResourceVersion: list.ResourceVersion}})
		if err != nil {
			return
		}
		defer w.Stop()
		synced.Store(true)
		defer synced.Store(false)
		wake()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-w.ResultChan():
				if !ok || ev.Type == watch.Error {
					return
				}
				if x, ok := ev.Object.(*VIPReservationClaim); ok && (strings.HasPrefix(x.Name, claimPrefix) || x.Spec.Requester == user) {
					wake()
				}
			}
		}
	}
	return ch, m.Add(manager.RunnableFunc(func(ctx context.Context) error {
		for ctx.Err() == nil {
			run(ctx)
			wake()
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Second):
			}
		}
		return nil
	}))
}

func (e *Engine) claimsDrained(ctx context.Context, db inventory) bool {
	if !e.ClaimAccess || !e.watchReady() {
		return false
	}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation == "Cooperative" || v.RiskUnknown || affectsEndpoint(v, "*") {
				return false
			}
		}
	}
	var list VIPReservationClaimList
	if e.Reader.List(ctx, &list) != nil {
		return false
	}
	for _, x := range list.Items {
		if strings.HasPrefix(x.Name, claimPrefix) || x.Spec.Requester == e.Controller {
			return false
		}
	}
	return e.endpointSafe(ctx, "*") && e.sameRecords(ctx, db) && e.writer.check(ctx)
}
func (e *Engine) watchReady() bool { return !e.EnforceClaims || e.claimSynced.Load() }
