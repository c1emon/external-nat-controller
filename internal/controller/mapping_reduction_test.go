package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// Single-entry fixtures have no unrepresented future choices.
func (e *Engine) prepareReservation(ctx context.Context, db inventory, a *api.NATMapping, p mapping.Plan, current func() bool) error {
	r := db[p.Owner.MappingUID]
	slots := int64(len(r.Entries))
	if r.Entries[p.Mapping.MappingID] == nil {
		slots++
	}
	return e.reserveEntry(ctx, db, a, p, slots, current)
}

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

func TestRequestSlotsRespectRetainedEntries(t *testing.T) {
	c, r, existing := existingMapping()
	rec := c.db["a"]
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = append(r.Gateway.Spec.ExternalIPGroups[0].Addresses, "203.0.113.11")
	r.Resolve()
	c.input.Requests[0] = r
	_, requests := c.input.PlanRequests(nil)
	if n := requestSlots(requests["a"], rec); n != 2 {
		t.Fatalf("counted a retained ID twice: %d", n)
	}
	existing.Cleaning = true
	r.Gateway.Spec.ExternalIPGroups[0].Addresses = r.Gateway.Spec.ExternalIPGroups[0].Addresses[1:]
	r.Resolve()
	c.input.Requests[0], c.input.Old = r, c.db.Prior("edge")
	_, requests = c.input.PlanRequests(nil)
	if q := requests["a"]; q.LogicalCount != 1 || requestSlots(q, rec) != 2 {
		t.Fatal("a removed ID subsidized the new entry")
	}
}

func TestStagedRequestCapacity(t *testing.T) {
	_, q, v := existingMapping()
	rec := newRecord("system", q.App, q.Gateway)
	rec.UID, rec.secret.UID, rec.secret.ResourceVersion = "record", "record", "1"
	v.Generation, v.Policy, v.Service = 1, "policy", target(q.App)
	rec.Entries[v.Mapping.MappingID] = v
	f := mapping.Facts{Revision: "3"}
	f.Capabilities.Limits.MaxRequestBytes = 1 << 20
	pad := func(room int) {
		t.Helper()
		data, err := encode(rec.journal)
		if err != nil {
			t.Fatal(err)
		}
		v.Policy += strings.Repeat("x", (1<<20)-len(data["journal"])-len(data["checksum"])-room)
	}
	t.Run("create", func(t *testing.T) {
		v.Base, v.Version = "", ""
		// WAL fits one existing entry alone, but consumes the space
		// reserved for the second, still unprepared choice.
		pad(32768 + 1536 + 3584 + 64)
		var batch applyGroup
		if !fits(q.App, rec, 2) || !batch.add(submission{q.App, v, 2}, rec, f) {
			t.Fatal("pre-registration budget")
		}
		if _, err := batch.stage("term", "round", f); err != errCapacity || v.Op != nil || v.Base != "" || len(batch.request.Upsert) != 0 {
			t.Fatal("registration ignored the rest of the request or failed to roll back")
		}
	})
	t.Run("delete", func(t *testing.T) {
		v.Policy, v.Base, v.Version, v.Cleaning = "policy", "1", "2", true
		peer := *v
		peer.Mapping.ExternalPort++
		var err error
		peer.Mapping, err = mapping.Identify(peer.Owner, peer.Mapping)
		if err != nil {
			t.Fatal(err)
		}
		rec.Entries[peer.Mapping.MappingID] = &peer
		pad(resultReserve + resultReserve/2)
		var batch applyGroup
		if !batch.add(submission{entry: v}, rec, f) || !batch.add(submission{entry: &peer}, rec, f) {
			t.Fatal("deletion group")
		}
		rollback, err := batch.stage("term", "round", f)
		if err != nil || len(batch.request.Delete) != 1 || v.Op == nil || peer.Op != nil || !recordFits(rec, resultReserve) {
			t.Fatal("whole-group receipt reserve or prefix rollback")
		}
		rollback()
		if v.Op != nil || peer.Op != nil {
			t.Fatal("staged deletion did not roll back")
		}
	})
}
