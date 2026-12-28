package controller

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const finalizer = "external-nat.clemon.icu/protection"
const termKey = "external-nat.clemon.icu/term"
const releaseKey = "external-nat.clemon.icu/release"

var errCapacity = errors.New("mapping capacity exceeded")

func hasNATFinalizer(a client.Object) bool { return slices.Contains(a.GetFinalizers(), finalizer) }
func (e *Engine) mark(ctx context.Context, a client.Object, add bool) error {
	if add && a.GetDeletionTimestamp() != nil {
		return errSync
	}
	uid, gen := a.GetUID(), a.GetGeneration()
	if uid == "" || a.GetResourceVersion() == "" {
		return errSync
	}
	if hasNATFinalizer(a) != add {
		o := a.DeepCopyObject().(client.Object)
		f := o.GetFinalizers()
		if add {
			f = append(f, finalizer)
		} else {
			f = slices.DeleteFunc(f, func(v string) bool { return v == finalizer })
		}
		o.SetFinalizers(f)
		_ = e.Writer.Update(ctx, o)
	}
	err := e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a)
	if !add && apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil || a.GetUID() != uid || a.GetGeneration() != gen || hasNATFinalizer(a) != add || add && a.GetDeletionTimestamp() != nil {
		return errSync
	}
	return nil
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
	return err == nil && int64(len(app)+extra)+32768+n*1024 <= 1<<20
}
func fits(a *api.NATMapping, r *record, n int64) bool {
	return checkCapacity(a, r, n, 0) == nil
}

func checkCapacity(a *api.NATMapping, r *record, n int64, results int) error {
	if !appFits(a, n) {
		return errCapacity
	}
	if r.Format == 3 {
		extra := 0
		for _, v := range r.Entries {
			if v.EvidenceGap != nil {
				return errCapacity
			}
			if v.Mapping.AddressType == "Dynamic" {
				extra += max(0, len(v.History)-1) * 512
			}
		}
		if extra > 0 && !appFitsExtra(a, n, extra) {
			return errCapacity
		}
	}
	reserve := 32768 + len(r.Entries)*1536 + max(0, int(n)-len(r.Entries))*3584
	return recordCapacity(r, max(reserve, results*resultReserve))
}

// Autonomous address changes can outgrow the journal after admission.
// Preserve the pre-read evidence, the highest attempted version, all
// operation/Claim fences and a conservative bound on contrary readings.
// Never save or publish an arbitrary prefix of the new endpoint set.
func (r *record) reserveCleanup() error {
	if r.Format != 3 {
		return nil
	}
	if err := recordCapacity(r, 32768+len(r.Entries)*1536); err != errCapacity {
		return err
	}
	previous, err := decode(r.secret)
	if err != nil {
		return err
	}
	for id, v := range r.Entries {
		if v.Mapping.AddressType != "Dynamic" || len(v.History) == 0 || v.Withdrawn {
			continue
		}
		var through time.Time
		for _, h := range v.History {
			if h.InvalidatedAt.After(through) {
				through = h.InvalidatedAt
			}
		}
		v.History = nil
		if old := previous.Entries[id]; old != nil && old.Version == v.Version {
			v.History = old.History
			if old.EvidenceGap != nil && old.EvidenceGap.After(through) {
				through = *old.EvidenceGap
			}
		}
		v.EvidenceGap = &through
		v.expireReview()
	}
	return recordCapacity(r, resultReserve)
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
	if r.Format == 3 {
		extra := 0
		for _, d := range c.input.Facts.Observation.Mappings {
			if d.Mapping.AddressType == "Dynamic" && r.Entries[d.Mapping.MappingID] != nil {
				extra += max(0, len(d.Endpoints)-1)*512 + len(d.Waiting)*128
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
	if size+reserve > 1<<20 || len(raw)+(reserve*4+2)/3 >= 1500<<10 {
		return errCapacity
	}
	return nil
}
func (e *Engine) start(ctx context.Context, a *api.NATMapping, g *api.NATGateway, db inventory, n int64) error {
	uid := string(a.UID)
	r := db[uid]
	if r == nil {
		if a.Status.StartedUID != "" {
			return errSync
		}
		r = newRecord(e.Namespace, a, g)
	}
	if r.App != client.ObjectKeyFromObject(a) || r.GatewayUID != string(g.UID) || r.Connection != connection(g.Spec) || !hasNATFinalizer(g) || !fits(a, r, n) || a.DeletionTimestamp != nil {
		return errSync
	}
	if err := e.mark(ctx, a, true); err != nil {
		return err
	}
	if r.secret.UID == "" {
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	if r.UID == "" {
		r.UID = string(r.secret.UID)
		if err := e.persist(ctx, r); err != nil {
			return err
		}
	}
	db[uid] = r
	if a.Status.StartedUID == "" {
		o := a.DeepCopy()
		o.Status.StartedUID = uid
		o.Status.StartBinding = r.binding()
		_ = e.Client.Status().Update(ctx, o)
		gen := a.Generation
		err := e.Reader.Get(ctx, client.ObjectKeyFromObject(a), a)
		if err != nil || a.Generation != gen {
			return errSync
		}
	}
	if !started(a, r) {
		return errSync
	}
	return nil
}
func started(a *api.NATMapping, r *record) bool {
	return r != nil && a.DeletionTimestamp == nil && hasNATFinalizer(a) && a.Status.CompletedUID == "" && a.Status.StartedUID == string(a.UID) && r.AppUID == string(a.UID) && r.UID != "" && a.Status.StartBinding == r.binding() && string(r.secret.UID) == r.UID
}
func (e *Engine) capacity(ctx context.Context, a *api.NATMapping, n int64) bool {
	if a.Status.StartedUID == "" {
		return a.Status.StartBinding == "" && appFits(a, n) && n*3584+32768 <= 1<<20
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
	if n == 0 && r.Format == 3 {
		// A compacted observation stops expansion. It must not stop the
		// applicant from shrinking the set and withdrawing those entries.
		return appFits(a, int64(len(r.Entries))) && recordFits(r, 32768+len(r.Entries)*1536)
	}
	return fits(a, r, max(n, int64(len(r.Entries))))
}
func (e *Engine) abort(ctx context.Context, a *api.NATMapping, db inventory) error {
	var live api.NATMapping
	if e.Reader.Get(ctx, client.ObjectKeyFromObject(a), &live) != nil || live.UID != a.UID || live.DeletionTimestamp == nil || live.Status.StartedUID != "" || live.Status.StartBinding != "" {
		return errSync
	}
	if r := db[string(a.UID)]; r != nil {
		if len(r.Entries) != 0 || r.App != client.ObjectKeyFromObject(&live) {
			return errSync
		}
		return e.removeRecord(ctx, r)
	}
	return e.mark(ctx, &live, false)
}
