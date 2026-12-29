package admission

import (
	v "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"testing"
)

func TestProtection(t *testing.T) {
	h := Hook{Controller: "writer"}
	r := admission.Request{}
	r.Operation = v.Update
	r.Kind.Kind = "NATMapping"
	r.OldObject.Raw = []byte(`{"kind":"NATMapping","apiVersion":"external-nat.clemon.icu/v1alpha1","metadata":{"name":"app"},"spec":{}}`)
	r.Object.Raw = []byte(`{"kind":"NATMapping","apiVersion":"external-nat.clemon.icu/v1alpha1","metadata":{"name":"app","finalizers":["external-nat.clemon.icu/protection"]},"spec":{}}`)
	if h.allow(t.Context(), r) {
		t.Fatal("untrusted")
	}
	r.UserInfo.Username = "writer"
	if !h.allow(t.Context(), r) {
		t.Fatal("narrow")
	}
	r.Object.Raw = []byte(`{"kind":"NATMapping","apiVersion":"external-nat.clemon.icu/v1alpha1","metadata":{"name":"app","finalizers":["external-nat.clemon.icu/protection","external-nat.clemon.icu/protection"]},"spec":{}}`)
	if h.allow(t.Context(), r) {
		t.Fatal("duplicate controller marker")
	}
	r.Object.Raw = []byte(`{"kind":"NATMapping","apiVersion":"external-nat.clemon.icu/v1alpha1","metadata":{"name":"app","finalizers":["external-nat.clemon.icu/protection"],"labels":{"extra":"x"}},"spec":{}}`)
	if h.allow(t.Context(), r) {
		t.Fatal("piggyback")
	}
}
