package claim

import (
	"testing"

	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestConsumerContract(t *testing.T) {
	s := runtime.NewScheme()
	AddToScheme(s)
	for _, kind := range []string{"VIPReservationClaim", "VIPReservationClaimList"} {
		if _, err := s.New(GroupVersion.WithKind(kind)); err != nil {
			t.Fatal(err)
		}
	}
	const user = "system:serviceaccount:team:controller"
	x := &VIPReservationClaim{
		ObjectMeta: meta.ObjectMeta{Name: "ext-nat-d351ebb80da571f1102609f0f7c93a3f38aca2b0de6c01755b1c7690", UID: "uid", Generation: 2, Annotations: map[string]string{TermAnnotation: "t", MappingAnnotation: "edge"}},
		Spec:       VIPReservationClaimSpec{ServiceRef: &ClaimReference{Namespace: "team", Name: "web", UID: "service"}, Requester: user, VIP: "192.0.2.1", Protocol: "TCP", ServicePort: 80, LoadBalancerClass: "incus-lb.clemon.icu/ovn", RequireAllocated: true, ReleasePolicy: "Explicit", Intent: "Reserve", RequestID: "request"},
		Status:     VIPReservationClaimStatus{ObservedGeneration: 2, RequestID: "request", Result: "Reserved"},
	}
	if !BelongsTo(x, user) || BelongsTo(x, user+"2") || x.CurrentResult() != "Reserved" {
		t.Fatal("consumer identity or receipt")
	}
	y := x.DeepCopy()
	y.Spec.ServiceRef.UID = "different"
	delete(y.Annotations, TermAnnotation)
	if y.Spec.Equal(x.Spec) || BelongsTo(y, user) || !BelongsTo(x, user) {
		t.Fatal("claim copy lost identity isolation")
	}
	for name, mutate := range map[string]func(*VIPReservationClaim){
		"generation":         func(v *VIPReservationClaim) { v.Generation++ },
		"request":            func(v *VIPReservationClaim) { v.Spec.RequestID = "next" },
		"empty identity":     func(v *VIPReservationClaim) { v.UID = "" },
		"unexpected release": func(v *VIPReservationClaim) { v.Status.Result = "Released" },
		"old reservation":    func(v *VIPReservationClaim) { v.Spec.Intent = "Release" },
	} {
		y := x.DeepCopy()
		mutate(y)
		if y.CurrentResult() != "" {
			t.Errorf("accepted stale receipt: %s", name)
		}
	}
	x.Spec.Intent = "Release"
	x.Status.Result = "Released"
	if x.CurrentResult() != "Released" {
		t.Fatal("lost confirmed release")
	}
}
