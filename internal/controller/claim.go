package controller

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"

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

func (e *Engine) claimsDrained(ctx context.Context, db inventory) (bool, error) {
	if !e.ClaimAccess || !e.watchReady() {
		return false, nil
	}
	independent := map[string]bool{}
	for _, r := range db {
		for _, v := range r.Entries {
			if v.Reservation != "Independent" || v.RiskUnknown {
				return false, nil
			}
			for _, risk := range v.Risks {
				if !scopedRisk(risk) {
					return false, nil
				}
			}
			independent[endpointName(v.Candidate)] = true
		}
	}
	// Only a risk positively scoped to an independent journal may remain.
	// It still blocks normal endpoint reuse.
	blocks := func(k string) bool { return !independent[k] }
	for _, r := range db {
		for _, v := range r.Entries {
			if affectedBy(v, blocks) {
				return false, nil
			}
		}
	}
	var list VIPReservationClaimList
	if err := e.Reader.List(ctx, &list); err != nil {
		return false, err
	}
	for _, x := range list.Items {
		if strings.HasPrefix(x.Name, claimPrefix) || x.Spec.Requester == e.Controller {
			return false, nil
		}
	}
	clear, err := e.gatewayRisksClear(ctx, func(s api.NATGatewayStatus) bool {
		return s.PendingRound != "" || s.ClaimDrainBlocked || slices.ContainsFunc(s.UnsafeEndpoints, blocks)
	})
	if err != nil || !clear {
		return false, err
	}
	if !e.sameRecords(ctx, db) || !e.writer.check(ctx) {
		return false, errSync
	}
	return true, nil
}
func (e *Engine) watchReady() bool { return !e.EnforceClaims || e.claimSynced.Load() }
