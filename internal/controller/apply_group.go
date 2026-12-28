package controller

import (
	"encoding/json/v2"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Each request has one Secret (hence one CAS boundary), one operation kind
// and one observed revision. A new control round is mandatory after sending.
type submission struct {
	app   *api.NATMapping
	entry *responsibility
	slots int64 // full request, including retained journal-only entries
}

func (s submission) kind() string {
	switch {
	case s.entry.Cleaning || s.entry.needsFence():
		return "Delete"
	case s.entry.Version != "":
		return "Restore"
	default:
		return "Create"
	}
}

type applyGroup struct {
	app     *api.NATMapping
	record  *record
	slots   int64
	kind    string
	entries []*responsibility
	request gateway.ApplyRequest
}

func (b *applyGroup) add(s submission, r *record, f mapping.Facts) bool {
	// Marshal exactly the same wire shape as Client.Apply, including both
	// arrays. Adding an item never changes the accepted prefix on failure.
	req := b.request
	if len(b.entries) == 0 {
		req = gateway.ApplyRequest{ExpectedRevision: f.Revision, Upsert: []gateway.Upsert{}, Delete: []string{}}
	}
	if s.kind() == "Delete" {
		req.Delete = append(req.Delete, s.entry.Mapping.MappingID)
	} else {
		req.Upsert = append(req.Upsert, gateway.Upsert{Intent: s.kind(), Mapping: s.entry.Mapping})
	}
	data, err := json.Marshal(req)
	if err != nil || !req.Valid() || uint64(len(data)) > f.Capabilities.Limits.MaxRequestBytes {
		return false
	}
	b.app, b.record, b.kind, b.request, b.slots = s.app, r, s.kind(), req, s.slots
	b.entries = append(b.entries, s.entry)
	return true
}

func (b *applyGroup) capacity() error {
	if b.kind == "Delete" {
		return recordCapacity(b.record, len(b.entries)*resultReserve)
	}
	if b.slots < int64(len(b.record.Entries)) {
		return errSync
	}
	return checkCapacity(b.app, b.record, b.slots, len(b.entries))
}

// Stage the largest leading set that leaves durable room for every receipt.
// A smaller prefix is allowed here because all contenders have already been
// admitted to the global plan and this is only a transport boundary.
func (b *applyGroup) stage(term, round string, f mapping.Facts) (func(), error) {
	var undos []func()
	rollback := func() {
		for _, undo := range undos {
			undo()
		}
	}
	for _, v := range b.entries {
		op := &operation{ID: fresh(), Term: term, Round: round, Expected: f.Revision, Kind: b.kind, Pending: true}
		if b.kind == "Restore" && v.sameRestore(f) {
			origin := v.Op.origin()
			op.ID, op.Rechecked, op.RestoreOrigin = v.Op.ID, true, &origin
		}
		review := v.Review
		v.Review = nil
		undo := v.register(op)
		undos = append(undos, func() { undo(); v.Review = review })
	}
	// Usually the whole group fits. Serialize that journal once, retrying
	// shorter prefixes only at the storage boundary.
	for len(undos) > 0 {
		if err := b.capacity(); err == nil {
			return rollback, nil
		} else if err != errCapacity {
			rollback()
			return nil, err
		}
		i := len(undos) - 1
		undos[i]()
		undos = undos[:i]
		b.entries = b.entries[:i]
		if b.kind == "Delete" {
			b.request.Delete = b.request.Delete[:i]
		} else {
			b.request.Upsert = b.request.Upsert[:i]
		}
	}
	return nil, errCapacity
}

// Client.Apply verifies the envelope and assigns only individually valid,
// unique results to requested IDs. An unscoped error leaves every result
// Unknown. A missing, duplicate or invalid ID must not erase its neighbours.
func (b *applyGroup) receipts(out gateway.Receipt, err error, now time.Time) []*operation {
	results := make(map[string]gateway.Result, len(out.Results))
	for _, v := range out.Results {
		if _, exists := results[v.MappingID]; exists {
			v = gateway.Result{MappingID: v.MappingID, Operation: b.kind, Outcome: "Unknown"}
		}
		results[v.MappingID] = v
	}
	var done []*operation
	for _, v := range b.entries {
		item := out
		item.Results = nil
		issue := err
		if result, ok := results[v.Mapping.MappingID]; ok && result.Operation == b.kind {
			item.Results = []gateway.Result{result}
			if err == gateway.ErrProtocol && out.Revision != nil && result.Outcome != "Unknown" {
				issue = nil
			}
		}
		if v.recordReceipt(item, issue, now) {
			done = append(done, v.Op)
		}
	}
	return done
}
