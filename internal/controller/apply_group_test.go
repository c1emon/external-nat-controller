//go:build integration

package controller

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Count logical mutations independently of HTTP grouping. The fixture
// still processes the original request, including lost-reply injections.
func countApply(t *testing.T, w http.ResponseWriter, r *http.Request, n *atomic.Int32) bool {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	var req gateway.ApplyRequest
	if err != nil || json.Unmarshal(raw, &req) != nil || !req.Valid() || len(req.Delete) > 0 && len(req.Upsert) > 0 ||
		slices.ContainsFunc(req.Upsert, func(u gateway.Upsert) bool { return u.Intent != req.Upsert[0].Intent }) {
		t.Error("malformed or mixed write")
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	n.Add(int32(len(req.Delete) + len(req.Upsert)))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return true
}

// Simulate a device committing both creates but losing only one result.
// Recovery must use observe, never recreate an acknowledged neighbour.
func TestApplyGroupPartialReply(t *testing.T) {
	var sends atomic.Int32
	missing := make(chan string, 1)
	ctx := t.Context()
	e, g, a, db, p, _ := interceptedFixture(t, "Independent", func(w http.ResponseWriter, req *http.Request, h http.Handler) bool {
		if req.URL.Path != gateway.Root+"apply" {
			return false
		}
		if sends.Add(1) != 1 {
			t.Error("repeated apply")
			return true
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out gateway.Receipt
		if json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Results) != 2 || out.Results[0].Outcome != "Accepted" || out.Results[1].Outcome != "Accepted" {
			t.Error("expected two successful creates")
			return true
		}
		missing <- out.Results[0].MappingID
		out.Results = out.Results[1:]
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, out)
		return true
	})
	q := p
	q.Mapping.ExternalPort, q.Mapping.TargetPort = 80, 80
	var err error
	q.Mapping, err = mapping.Identify(p.Owner, q.Mapping)
	must(t, err)
	must(t, e.prepareReservation(ctx, db, a, q, func() bool { return true }))
	r := db[string(a.UID)]
	ids := []string{p.Mapping.MappingID, q.Mapping.MappingID}
	slices.Sort(ids)
	first, last := r.Entries[ids[0]], r.Entries[ids[1]]
	items := []submission{{a, last, 2}, {a, first, 2}}
	_, err = e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
		one := f
		one.Capabilities.Limits.MaxBatch = 1
		group, err := e.selectGroup(ctx, g, db, items, one)
		must(t, err)
		if len(group.entries) != 1 || group.entries[0] != first {
			t.Fatal("maxBatch / mappingId order")
		}
		one = f
		payload, err := json.Marshal(group.request)
		must(t, err)
		one.Capabilities.Limits.MaxRequestBytes = uint64(len(payload) + 16) // both individuals fit, the pair does not
		group, err = e.selectGroup(ctx, g, db, items, one)
		must(t, err)
		if len(group.entries) != 1 || group.entries[0] != first || last.Rejection != "" {
			t.Fatal("byte bound")
		}
		calls := 0
		must(t, e.submitSet(ctx, cl, g, db, items, f, func() bool { calls++; return calls == 1 }))
		if sends.Load() != 0 || first.Op != nil || last.Op != nil {
			t.Fatal("aborted group was not rolled back")
		}
		before := cl.BeforeSend
		cl.BeforeSend = func(ctx context.Context) bool {
			if !before(ctx) {
				return false
			}
			var sec core.Secret
			must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(r.secret), &sec))
			journal, err := decode(&sec)
			must(t, err)
			for _, id := range ids {
				op := journal.Entries[id].Op
				if op == nil || !op.Pending || op.Kind != "Create" || op.Expected != f.Revision || op.Round != g.Status.PendingRound || op.ID != r.Entries[id].Op.ID {
					t.Fatal("incomplete write-ahead registration")
				}
			}
			if first.Op.ID == last.Op.ID {
				t.Fatal("shared operation identity")
			}
			return true
		}
		return e.submitSet(ctx, cl, g, db, items, f, func() bool { return true })
	})
	must(t, err)
	if len(missing) != 1 {
		t.Fatal("create not sent")
	}
	lost := <-missing
	var sec core.Secret
	must(t, e.Reader.Get(ctx, client.ObjectKeyFromObject(r.secret), &sec))
	journal, err := decode(&sec)
	must(t, err)
	f, err := e.poll(ctx, g, nil)
	must(t, err)
	for _, id := range ids {
		v := journal.Entries[id]
		if v.Op == nil || v.Op.Pending != (id == lost) || (v.Version == "") != (id == lost) {
			t.Fatal("lost receipt contaminated another ID")
		}
		v.inspect(f.Observation, true)
		if v.Op.Pending || v.Version == "" || sends.Load() != 1 {
			t.Fatal("observe did not resolve the lost result")
		}
	}
}

func TestSplitRestoreReplay(t *testing.T) {
	ctx := t.Context()
	var sends atomic.Int32
	e, g, a, db, p, d := interceptedFixture(t, "Independent", func(_ http.ResponseWriter, req *http.Request, _ http.Handler) bool {
		if req.URL.Path == gateway.Root+"apply" {
			switch sends.Add(1) {
			case 2, 3:
				// No effect, same revision, repeated network loss.
				panic(http.ErrAbortHandler)
			}
		}
		return false
	})
	q := p
	q.Mapping.ExternalPort, q.Mapping.TargetPort = 80, 80
	var err error
	q.Mapping, err = mapping.Identify(p.Owner, q.Mapping)
	must(t, err)
	must(t, e.prepareReservation(ctx, db, a, q, func() bool { return true }))
	ids := []string{p.Mapping.MappingID, q.Mapping.MappingID}
	slices.Sort(ids)
	entries := func() (*responsibility, *responsibility) {
		r := db[string(a.UID)]
		return r.Entries[ids[0]], r.Entries[ids[1]]
	}
	run := func(limit uint64) {
		t.Helper()
		_, err := e.managed(ctx, g, nil, &authVersions{}, func(cl *gateway.Client, f mapping.Facts) error {
			f.Capabilities.Limits.MaxBatch = limit
			first, last := entries()
			var writes []submission
			for _, v := range []*responsibility{first, last} {
				f.Decisions[v.Mapping.MappingID] = "Allow"
				v.inspect(f.Observation, true)
				if v.Version == "" || v.Phase == "Stopped" {
					writes = append(writes, submission{a, v, 2})
				}
			}
			if err := e.changedRecord(ctx, db[string(a.UID)]); err != nil {
				return err
			}
			return e.submitSet(ctx, cl, g, db, writes, f, func() bool { return true })
		})
		must(t, err)
		db, err = e.recover(ctx)
		must(t, err)
	}
	run(2)
	for _, id := range ids {
		if !d.Stop(id) {
			t.Fatal("cannot stop fixture")
		}
	}
	run(2)
	first, last := entries()
	if first.Op == nil || last.Op == nil || !first.Op.Pending || !last.Op.Pending || first.Op.Kind != "Restore" || first.Op.Round != last.Op.Round {
		t.Fatal("lost initial Restore")
	}
	run(1)
	first, last = entries()
	if !first.Op.Pending || !last.Op.Pending || first.Op.Round == last.Op.Round || first.Op.origin() != last.Op.origin() {
		t.Fatal("split retry lost its origin or dispatch round")
	}
	run(1)
	run(1)
	first, last = entries()
	if sends.Load() != 5 || first.Op.Pending || last.Op.Pending || first.Op.Outcome != "Accepted" || last.Op.Outcome != "Accepted" {
		t.Fatal("pending siblings blocked replay", sends.Load())
	}
}
