package controller

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestJournalPendingFence(t *testing.T) {
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "demo", Namespace: "default", UID: "x"}}
	g := &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: "edge", UID: "g"}}
	r := newRecord("system", a, g)
	r.UID = "record"
	r.secret.UID = "record"
	r.secret.ResourceVersion = "1"
	candidate := candidates()[0].Choices[0].Options[0]
	candidate.Owner = mapping.Owner{MappingUID: "x", GatewayUID: "g", ServiceUID: "s", GroupID: "1"}
	candidate.Group = "public"
	v := &responsibility{Candidate: candidate, Generation: 1, Policy: "1", Service: client.ObjectKey{Namespace: "default", Name: "web"}}
	id := candidate.Mapping.MappingID
	r.Entries[id] = v
	v.register(&operation{Kind: "Create", ID: "create", Term: "t", Round: "one", Expected: "1", Pending: true})
	v.register(&operation{Kind: "Delete", ID: "delete", Term: "t", Round: "two", Expected: "2", Pending: true})
	data, err := encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	r.secret.Data = data
	restored, err := decode(r.secret)
	if err != nil {
		t.Fatal(err)
	}
	got := restored.Entries[id]
	if restored.Format != 1 || got == nil || !got.needsFence() || got.Base != "1" || got.CreateOp == nil || got.CreateOp.ID != "create" || got.Op.ID != "delete" {
		t.Fatal("lost the outstanding create or its fencing delete")
	}
	if restored.binding() != r.binding() {
		t.Fatal("binding changed during recovery")
	}
	r.secret.Data["journal"][0] ^= 1
	if _, err := decode(r.secret); err == nil {
		t.Fatal("damaged journal accepted")
	}
	v.Withdrawn = true
	if _, err := encode(r.journal); err == nil {
		t.Fatal("withdrawal without cleanup accepted")
	}
}
