package controller

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var errCapacity = errors.New("mapping capacity exceeded")

const (
	objectBudget    = 1 << 20
	objectReserve   = 32 << 10
	newEntryReserve = 3584
)

func (r *record) cleanupReserve() int {
	return objectReserve + len(r.Entries)*1536
}

func (r *record) hasDynamic() bool {
	for _, v := range r.Entries {
		if v.Mapping.AddressType == "Dynamic" {
			return true
		}
	}
	return false
}

// One actual endpoint is already covered by the logical slot.
func dynamicExtra(endpoints, waiting int) int {
	return max(0, endpoints-1)*512 + waiting*128
}

// Count complete objects including metadata. The base allowance covers
// one endpoint per choice. Dynamic observations can require many more.
func appFits(a *api.NATMapping, n int64) bool {
	return appFitsExtra(a, n, 0)
}

func appFitsExtra(a *api.NATMapping, n int64, extra int) bool {
	if n < 0 || n > mapping.MaxChoices {
		return false
	}
	if extra > 0 {
		// The projected results replace the previous ones on publication.
		next := *a
		next.Status.Mappings = nil
		a = &next
	}
	app, err := json.Marshal(a)
	return err == nil && int64(len(app)+extra)+objectReserve+n*1024 <= objectBudget
}

func fits(a *api.NATMapping, r *record, n int64) bool {
	return checkCapacity(a, r, n, 0) == nil
}

func checkCapacity(a *api.NATMapping, r *record, n int64, results int) error {
	if !appFits(a, n) {
		return errCapacity
	}
	extra := 0
	for _, v := range r.Entries {
		if v.EvidenceGap != nil {
			return errCapacity
		}
		if v.Mapping.AddressType == "Dynamic" {
			extra += dynamicExtra(len(v.History), 0)
		}
	}
	if extra > 0 && !appFitsExtra(a, n, extra) {
		return errCapacity
	}
	reserve := r.cleanupReserve() + max(0, int(n)-len(r.Entries))*newEntryReserve
	return recordCapacity(r, max(reserve, results*resultReserve))
}

// A slot can reuse an existing entry only for that exact mapping ID. A
// pending withdrawal must not subsidize the entry replacing it.
func requestSlots(q mapping.RequestPlan, r *record) int64 {
	n := check.Size(q.Request)
	if r != nil {
		for id := range r.Entries {
			if _, represented := q.ByID[id]; !represented {
				n++
			}
		}
	}
	return n
}

// Planning runs against the recovered inventory for this pass. A write
// still needs live dependency and Secret checks, including after staging.
func (c *cycle) requestFits(q mapping.RequestPlan) bool {
	if q.App.DeletionTimestamp != nil || q.Gateway == nil {
		return true
	}
	r := c.db[string(q.App.UID)]
	if r == nil {
		r = newRecord(c.Namespace, q.App, q.Gateway)
	}
	n := requestSlots(q, r)
	if r.hasDynamic() {
		extra := 0
		for _, d := range c.input.Facts.Observation.Mappings {
			if d.Mapping.AddressType == "Dynamic" && r.Entries[d.Mapping.MappingID] != nil {
				extra += dynamicExtra(len(d.Endpoints), len(d.Waiting))
			}
		}
		if !appFitsExtra(q.App, n, extra) {
			return false
		}
	}
	return fits(q.App, r, n)
}

func recordFits(r *record, reserve int) bool {
	return recordCapacity(r, reserve) == nil
}

func recordCapacity(r *record, reserve int) error {
	s := *r.secret
	// Display hints are evicted before a core write needs space. Never
	// modify the snapshot used for the next UID and resource version check.
	if _, ok := s.Annotations[sourceAnnotation]; ok {
		s.Annotations = maps.Clone(s.Annotations)
		delete(s.Annotations, sourceAnnotation)
	}
	data, err := encode(r.journal)
	if err != nil {
		return err
	}
	s.Data = data
	return secretCapacity(&s, reserve)
}

func secretCapacity(s *core.Secret, reserve int) error {
	size := 0
	for _, v := range s.Data {
		size += len(v)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return errSync
	}
	if size+reserve > objectBudget || len(raw)+(reserve*4+2)/3 >= 1500<<10 {
		return errCapacity
	}
	return nil
}

func (e *Engine) capacity(ctx context.Context, a *api.NATMapping, n int64) bool {
	if a.Status.StartedUID == "" {
		return a.Status.StartBinding == "" && appFits(a, n) && n*newEntryReserve+objectReserve <= objectBudget
	}
	if n < 0 {
		return false
	}
	var s core.Secret
	if e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: prefix + string(a.UID)}, &s) != nil {
		return false
	}
	r, err := decode(&s)
	if err != nil || a.Status.StartedUID != string(a.UID) || r.App != client.ObjectKeyFromObject(a) ||
		r.UID == "" || r.binding() != a.Status.StartBinding {
		return false
	}
	// A reduction can request no new slots. Keep reserving both status
	// and journal space for every existing entry, including pending cleanup.
	if n == 0 && r.hasDynamic() {
		// A compacted observation stops expansion. It must not stop the
		// applicant from shrinking the set and withdrawing those entries.
		return appFits(a, int64(len(r.Entries))) && recordFits(r, r.cleanupReserve())
	}
	return fits(a, r, max(n, int64(len(r.Entries))))
}

func (rec *record) limitProjection(app *api.NATMapping, s *api.NATMappingStatus) {
	if rec == nil || !rec.hasDynamic() {
		return
	}
	// The waiting list can grow independently of the Secret. Replace
	// oversized details as a unit and retain the logical diagnosis.
	next := *app
	next.Status = *s
	if !appFits(&next, 0) {
		s.Reason = "CapacityExceeded"
		for i := range s.Mappings {
			m := &s.Mappings[i]
			if v := rec.statusEntry(m.MappingID); v != nil && v.Mapping.AddressType == "Dynamic" {
				m.Endpoints, m.Waiting = nil, nil
				m.Eligible, m.Reason = "Unknown", "CapacityExceeded"
			}
		}
		for i := range s.Decisions {
			d := &s.Decisions[i]
			if v := rec.statusEntry(d.MappingID); v != nil && v.Mapping.AddressType == "Dynamic" {
				d.Eligible, d.Reason = "Unknown", "CapacityExceeded"
			}
		}
	}
}
