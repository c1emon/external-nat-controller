package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestWaitingRenewalJournal(t *testing.T) {
	_, q, old := existingMapping()
	r := newRecord("system", q.App, q.Gateway)
	r.UID = "record"
	c := old.Candidate
	c.Reservation, c.Owner.Class = "Cooperative", mapping.IncusClass
	var err error
	c.Mapping, err = mapping.Identify(c.Owner, c.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	v := &responsibility{Candidate: c, Service: target(q.App), Policy: "p", Generation: 1,
		Requester: policySA, Intent: "Reserve", RequestID: "id", ReservationUID: "uid",
		RequestGeneration: 1, ReservationGeneration: 1, Invalidated: true, Cleaning: true, Withdrawn: true}
	r.Entries[c.Mapping.MappingID] = v
	data, err := encode(r.journal)
	if err != nil || bytes.Contains(data["journal"], []byte("WaitingRenewal")) {
		t.Fatal("unexpected renewal marker", err)
	}
	v.WaitingRenewal = true
	// The renewal marker must survive even if the display hint is lost.
	r.secret.UID, r.secret.ResourceVersion = "record", "1"
	data, err = encode(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	r.secret.Data = data
	restored, err := decode(r.secret)
	if err != nil || !restored.Entries[c.Mapping.MappingID].WaitingRenewal {
		t.Fatal("waiting receiver lost", err)
	}
	r.secret.Data, err = encode(restored.journal)
	if err != nil || !bytes.Equal(r.secret.Data["journal"], data["journal"]) {
		t.Fatal("recovery changed the renewal record", err)
	}
	for _, change := range []func(*responsibility){
		func(v *responsibility) { v.Reservation = "Independent" },
		func(v *responsibility) { v.ReservationUID = "" },
		func(v *responsibility) { v.Invalidated = false },
		func(v *responsibility) { v.Withdrawn = false },
	} {
		bad := *v
		change(&bad)
		r.Entries[c.Mapping.MappingID] = &bad
		if r.valid() {
			t.Fatal("inconsistent renewal receiver accepted")
		}
	}
	r.Entries[c.Mapping.MappingID] = v
	v.RiskUnknown, v.ModeChanged, v.RenewID, v.ReservationGeneration = true, true, "next", 2
	if !r.valid() || v.readyForRenewal() {
		t.Fatal("a late risk or deletion must remain recoverable without authorizing renewal")
	}
}

func TestJournalCandidateScope(t *testing.T) {
	q := dualSlots()
	q.App.Name = "app"
	r := newRecord("system", q.App, q.Gateway)
	r.UID, r.secret.UID, r.secret.ResourceVersion = "record", "record", "1"
	var original mapping.Candidate
	for _, ch := range q.Choices {
		if ch.Family == "IPv6" && ch.Protocol == "UDP" {
			original = ch.Options[0]
		}
	}
	// Removing the current policy and group does not cancel cleanup duties.
	q.Gateway.Spec = api.NATGatewaySpec{}
	for _, tc := range []string{"recover", "dynamic", "direct", "group", "owner", "key", "id", "target", "external"} {
		t.Run(tc, func(t *testing.T) {
			c := original
			switch tc {
			case "dynamic":
				c.Mapping.AddressType, c.Mapping.ExternalAddress = "Dynamic", ""
			case "direct":
				c.Owner.GroupID, c.Group = "", ""
				c.Mapping.Mode, c.Mapping.AddressType = "Firewall", "Direct"
				c.Mapping.ExternalAddress, c.Mapping.TargetAddress = "2606:4700::1", "2606:4700::1"
			}
			m, err := mapping.Identify(c.Owner, c.Mapping)
			if err != nil {
				t.Fatal(err)
			}
			c.Mapping = m
			key := m.MappingID
			switch tc {
			case "group":
				c.Group = ""
			case "owner":
				c.Owner.GroupID = ""
			case "key":
				key = "another"
			case "id":
				c.Mapping.MappingID = "another"
			case "target":
				c.Mapping.TargetAddress = "FD92:0::40"
			case "external":
				c.Mapping.ExternalAddress = "FD40:0::2"
			}
			r.Entries = map[string]*responsibility{key: {
				Candidate: c, Service: target(q.App), Generation: 1, Policy: "1", Cleaning: true,
			}}
			b, err := json.Marshal(r.journal, json.Deterministic(true))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(b)
			r.secret.Data = map[string][]byte{"journal": b, "checksum": sum[:]}
			_, writeErr := encode(r.journal)
			_, readErr := decode(r.secret)
			want := tc == "recover" || tc == "direct" || tc == "dynamic"
			if (writeErr == nil) != want || (readErr == nil) != want {
				t.Fatalf("encode %v, decode %v", writeErr, readErr)
			}
		})
	}
}

func TestJournalFormat(t *testing.T) {
	_, _, r, _ := sourceFixture(t)
	if r.Format != 3 {
		t.Fatal("unexpected format for static DNAT")
	}
	for _, field := range []string{"PortError", "ModeChanged", "Unscoped", "RequestGeneration", "WaitingRenewal"} {
		if bytes.Contains(r.secret.Data["journal"], []byte(`"`+field+`"`)) {
			t.Fatal("unexpected field in static independent entry", field)
		}
	}
	for _, format := range []int{0, 1, 2, 4} {
		r.Format = format
		b, err := json.Marshal(r.journal)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		r.secret.Data = map[string][]byte{"journal": b, "checksum": sum[:]}
		if _, err := decode(r.secret); err == nil {
			t.Fatal("read incompatible format", format)
		}
		if _, err := encode(r.journal); err == nil {
			t.Fatal("wrote incompatible format", format)
		}
	}
}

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
	if bytes.Contains(data["journal"], []byte(`"Rechecked"`)) {
		t.Fatal("unexpected recheck marker")
	}
	r.secret.Data = data
	restored, err := decode(r.secret)
	if err != nil {
		t.Fatal(err)
	}
	got := restored.Entries[id]
	if got == nil || !got.needsFence() || got.Base != "1" || got.CreateOp == nil || got.CreateOp.ID != "create" || got.Op.ID != "delete" {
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
