package controller

import (
	"encoding/json"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReductionCapacity(t *testing.T) {
	c, request, entry := existingMapping()
	app := request.App
	app.Status = api.NATMappingStatus{}
	fitsRequest := func(slots int64) bool { return c.capacity(t.Context(), app, slots) }
	if !fitsRequest(256) || fitsRequest(310) || !fitsRequest(0) || fitsRequest(-1) {
		t.Fatal("invalid pre-start capacity")
	}
	app.Annotations = map[string]string{"large": strings.Repeat("x", (1<<20)-32768)}
	if fitsRequest(0) {
		t.Fatal("metadata consumed cleanup space before startup")
	}
	app.Annotations = nil
	rec := newRecord(c.Namespace, app, request.Gateway)
	rec.UID, rec.secret.UID, rec.secret.ResourceVersion = "secret", "secret", "1"
	entry.Generation, entry.Policy, entry.Service = 1, "current", client.ObjectKeyFromObject(request.Service)
	entry.Cleaning = true
	rec.Entries[entry.Mapping.MappingID] = entry
	store := func() {
		t.Helper()
		data, err := encode(rec.journal)
		if err != nil {
			t.Fatal(err)
		}
		rec.secret.Data = data
		c.Reader = fake.NewClientBuilder().WithObjects(rec.secret).Build()
	}
	store()
	app.Status.StartedUID = string(app.UID)
	app.Status.StartBinding = rec.binding()
	if !fitsRequest(0) || fitsRequest(310) {
		t.Fatal("bound cleanup should fit without future additions")
	}
	app.Status.StartBinding = "wrong"
	if fitsRequest(0) {
		t.Fatal("accepted unverified Secret")
	}
	app.Status.StartBinding = rec.binding()
	app.Annotations = map[string]string{"extra": ""}
	raw, err := json.Marshal(app)
	if err != nil {
		t.Fatal(err)
	}
	app.Annotations["extra"] = strings.Repeat("x", (1<<20)-32768-len(raw)-512)
	if fitsRequest(0) {
		t.Fatal("metadata used the old entry's status reserve")
	}
	app.Annotations = nil
	entry.Policy = strings.Repeat("x", (1<<20)-32768-len(rec.secret.Data["journal"])-512)
	store()
	if fitsRequest(0) {
		t.Fatal("existing journal consumed cleanup space")
	}
}
