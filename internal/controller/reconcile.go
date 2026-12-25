package controller

import (
	"context"
	"errors"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"net/http"
	"reflect"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"strings"
	"time"
)

// History is empty in C2 except in isolated fixtures. Never infer it from
// public status, device IDs or absence from a single observation.
type History interface {
	Prior(string) []mapping.Prior
	CanReplace(Snapshot) bool
}
type Options struct {
	// Only isolated integration harnesses select a writable gateway.
	writeGateway          string
	Namespace, Controller string
	History               History
	OnPlans               func(string, []mapping.Plan)
}

func Wire(m ctrl.Manager, o Options) error {
	e := &Engine{Store: &Store{Reader: m.GetAPIReader(), Writer: m.GetClient(), Namespace: o.Namespace}, Client: m.GetClient()}
	if o.History != nil {
		e.Risk = func(n string) bool { return len(o.History.Prior(n)) > 0 }
	}
	if o.History == nil {
		e.writer = &writer{Store: e.Store}
		if err := m.Add(e.writer); err != nil {
			return err
		}
	}
	w := m.GetWebhookServer()
	w.Register("/validate", &admission.Webhook{Handler: check.Hook{Reader: e.Reader, Capacity: e.capacity, Controller: o.Controller, Protect: e.protect, Policy: func(ctx context.Context) *mapping.Policy { return e.Read(ctx).Policy }}})
	started := w.StartedChecker()
	ready := func(req *http.Request) error {
		if err := started(req); err != nil {
			return err
		}
		// Verify API server routing and fail-closed validation on the actual path.
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		zero := intstr.FromInt(0)
		probe := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: o.Namespace, GenerateName: "validation-probe-"}, Spec: api.NATMappingSpec{Gateway: "probe", ServiceRef: api.ServiceReference{Name: "probe"}, Mappings: []api.MappingGroup{{ExternalPorts: &zero}}}}
		err := e.Client.Create(ctx, probe, client.DryRunAll)
		if err == nil || !strings.Contains(err.Error(), "invalid or protected external NAT resource") {
			return errSync
		}
		return nil
	}
	return Setup(m, o.Namespace, ready, func(ctx context.Context, b Batch) (time.Duration, error) {
		after, err := e.process(ctx, b, o)
		if err != nil {
			return 0, errors.New("dependencies changed or unavailable")
		}
		return after, nil
	})
}
func (e *Engine) process(ctx context.Context, b Batch, o Options) (after time.Duration, failure error) {
	var db inventory
	if e.writer != nil {
		c, done, err := e.writer.enter(ctx)
		if err != nil {
			return 0, err
		}
		defer done()
		ctx = c
		e.serial.Lock()
		defer e.serial.Unlock()
		defer func() {
			if failure != nil && e.writer.check(ctx) {
				e.redactDenied(ctx, b)
			}
		}()
		if !e.writer.check(ctx) {
			return 0, errSync
		}
		db, err = e.recover(ctx)
		if err != nil {
			return 0, err
		}
	}
	accounted := true
	snap := e.sync(ctx, func(s Snapshot) bool {
		if o.History != nil {
			return o.History.CanReplace(s)
		}
		accounted = e.revoke(ctx, db, s)
		return accounted
	})
	if !accounted || !e.revoke(ctx, db, snap) {
		return 0, errSync
	}
	for _, r := range db {
		if r.Gateway == b.Name && len(r.Entries) > 0 && (b.Gateway == nil || r.GatewayUID != string(b.Gateway.UID) || r.Connection != connection(b.Gateway.Spec)) {
			return 0, errSync
		}
	}
	if b.Name == "" {
		if !snap.Current && snap.Source != "" {
			return 30 * time.Second, nil
		}
		return 0, nil
	}
	in := mapping.Input{Gateway: b.Gateway, Current: snap.Current, PolicyVersion: snap.Version}
	in.Old = db.Prior(b.Name)
	if o.History != nil {
		in.Old = o.History.Prior(b.Name)
	}
	g := b.Gateway
	usable := false
	retry := false
	var refs authVersions
	switch {
	case g == nil:
		var live api.NATGateway
		if err := e.Reader.Get(ctx, client.ObjectKey{Name: b.Name}, &live); err == nil || client.IgnoreNotFound(err) != nil {
			return 0, errSync
		}
		in.Facts.Reason = "WaitingGateway"
	case g.DeletionTimestamp != nil:
		in.Facts.Reason = "Deleting"
	default:
		valid, err := check.Historical(ctx, e.Reader, g, "NATGateway")
		if err != nil {
			return 0, err
		}
		if !valid {
			in.Facts.Reason = "InvalidGateway"
			in.Gateway = nil
		} else {
			if e.writer != nil {
				if err := e.mark(ctx, g, true); err != nil {
					return 0, err
				}
			}
			prev := g.Status
			identity(g)
			if err = e.save(ctx, g, prev); err != nil {
				return 0, err
			}
			usable, err = endpointAvailable(ctx, e.Reader, g)
			if err != nil {
				return 0, err
			}
			if !usable {
				in.Facts.Reason = "EndpointConflict"
			}
			after, _ = time.ParseDuration(string(g.Spec.CheckInterval))
		}
	}
	if err := e.actions(ctx, g, b.Actions, usable); err != nil {
		return 0, err
	}
	for i := range b.Mappings {
		r := e.resolve(ctx, &b.Mappings[i], in.Gateway, snap.Policy)
		in.Requests = append(in.Requests, r)
	}
	var active *cycle
	if e.writer != nil && b.Name == o.writeGateway {
		active = &cycle{Engine: e, batch: b, db: db, input: in, snap: snap, refs: &refs}
		if !e.current(ctx, b, in, snap, usable) {
			return 0, errSync
		}
		if err := active.local(ctx); err != nil {
			return 0, err
		}
		in.Old = db.Prior(b.Name)
		active.input = in
		active.invalidate(ctx)
	}
	// A failed management write blocks expansion but not independently
	// provable local revocations. Discard the failed writer's local copy.
	fallback := func() bool {
		retry = true
		in.Facts = mapping.Facts{Reason: "ManagementUnknown"}
		refs = authVersions{}
		var live api.NATGateway
		if e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live) != nil || live.UID != g.UID || live.Generation != g.Generation {
			return false
		}
		*g = live
		return true
	}
	if usable {
		var err error
		if active == nil {
			in.Facts, err = e.readRound(ctx, g, in.Requests, &refs)
		} else {
			in.Facts, err = e.managed(ctx, g, in.Requests, &refs, func(cl *gateway.Client, f mapping.Facts) error { return active.run(ctx, cl, f) })
		}
		if (err != nil || !refs.current(ctx, e, g)) && !fallback() {
			return 0, errSync
		}
	}
	if in.Facts.InvalidatedRead {
		in.Facts = mapping.Facts{InvalidatedRead: true, Reason: "GatewayUnknown", Capabilities: in.Facts.Capabilities}
		after = time.Second
	}
	if active != nil && active.submitted {
		if retry {
			return 0, errSync
		}
		return time.Second, nil
	}
	if e.writer != nil && active == nil && g != nil && g.DeletionTimestamp != nil {
		return time.Second, e.finishGateway(ctx, g, db)
	}
	if !retry && g != nil && g.DeletionTimestamp == nil {
		prev := g.DeepCopy().Status
		management(g, in.Facts)
		if err := e.save(ctx, g, prev); err != nil && !fallback() {
			return 0, errSync
		}
		for _, until := range []time.Time{until(g.Status.AllUntil), until(g.Status.WriteUntil)} {
			if d := time.Until(until); d > 0 && (after <= 0 || d < after) {
				after = d
			}
		}
	}
	if !snap.Current && snap.Source != "" && (after == 0 || after > 30*time.Second) {
		after = 30 * time.Second
	}
	if active != nil {
		if retry {
			return 0, errSync
		}
		if err := active.exit(ctx, in.Facts); err != nil {
			return 0, err
		}
		in.Old = db.Prior(b.Name)
		if after <= 0 || after > 30*time.Second {
			after = 30 * time.Second
		}
	}
	in.Now = time.Now()
	plans := in.Plans()
	if !e.current(ctx, b, in, snap, usable) || !refs.current(ctx, e, g) {
		return 0, errSync
	}
	for _, r := range in.Requests {
		if e.writer != nil && r.App.DeletionTimestamp != nil && r.App.Status.StartedUID == "" && protectedObject(r.App) {
			if err := e.abort(ctx, r.App, db); err != nil {
				return 0, err
			}
			continue
		}
		if active != nil && g != nil && snap.Current {
			for _, p := range plans {
				if p.Action == mapping.Add && p.Owner.MappingUID == string(r.App.UID) {
					if !e.capacity(ctx, r.App, check.Size(r)) {
						r.Reason = "CapacityExceeded"
						break
					}
					if err := e.start(ctx, r.App, g, db, check.Size(r)); err != nil {
						return 0, err
					}
					if err := active.preparePlan(ctx, r.App, p); err != nil {
						return 0, err
					}
				}
			}
		}
		status := mapping.Public(r, plans)
		if active != nil {
			if r.App.DeletionTimestamp != nil && r.App.Status.StartedUID != "" {
				rec := db[string(r.App.UID)]
				if rec == nil || len(rec.Entries) == 0 {
					if err := e.complete(ctx, r.App, db); err != nil {
						return 0, err
					}
					continue
				}
			}
			status = e.results(ctx, r, plans, db, in.Facts, snap.Current)
		}
		status.StartedUID = r.App.Status.StartedUID
		status.StartBinding = r.App.Status.StartBinding
		status.CompletedUID = r.App.Status.CompletedUID
		status.CompletedDeletion = r.App.Status.CompletedDeletion
		if !reflect.DeepEqual(status, r.App.Status) {
			r.App.Status = status
			if err := e.Client.Status().Update(ctx, r.App); err != nil {
				return 0, err
			}
		}
	}
	if o.OnPlans != nil {
		o.OnPlans(b.Name, plans)
	}
	if retry {
		return 0, errSync
	}
	return after, nil
}

// Indexed lists drive scheduling. Recheck the whole competing set directly
// before publication so a newly arrived request cannot be silently omitted.
func (e *Engine) current(ctx context.Context, b Batch, in mapping.Input, s Snapshot, usable bool) bool {
	latest := e.Read(ctx)
	if latest.Version != s.Version || latest.Source != s.Source || latest.Current != s.Current {
		return false
	}
	var g api.NATGateway
	err := e.Reader.Get(ctx, client.ObjectKey{Name: b.Name}, &g)
	if b.Gateway == nil {
		if err == nil || client.IgnoreNotFound(err) != nil {
			return false
		}
	} else if err != nil || g.UID != b.Gateway.UID || g.ResourceVersion != b.Gateway.ResourceVersion || usable && !unique(ctx, e.Reader, &g) {
		return false
	}
	var list api.NATMappingList
	if e.Reader.List(ctx, &list) != nil {
		return false
	}
	versions := map[string]string{}
	for _, x := range list.Items {
		if string(x.Spec.Gateway) == b.Name {
			versions[string(x.UID)] = x.ResourceVersion
		}
	}
	if len(versions) != len(in.Requests) {
		return false
	}
	for _, r := range in.Requests {
		if versions[string(r.App.UID)] != r.App.ResourceVersion {
			return false
		}
		if r.Service != nil || r.Reason == "WaitingService" {
			var live core.Service
			err := e.Reader.Get(ctx, target(r.App), &live)
			if r.Service == nil {
				if err == nil || client.IgnoreNotFound(err) != nil {
					return false
				}
			} else if err != nil || live.UID != r.Service.UID || live.ResourceVersion != r.Service.ResourceVersion {
				return false
			}
		}
	}
	return true
}

// A broken journal must block effects, but cannot justify publishing a
// previously authorized target. Read only the committed policy, never the
// candidate, and update status with the live object's UID and RV.
func (e *Engine) redactDenied(ctx context.Context, b Batch) {
	p := e.Read(ctx).Policy
	var apps api.NATMappingList
	if e.Reader.List(ctx, &apps) != nil {
		return
	}
	for i := range apps.Items {
		a := &apps.Items[i]
		if b.Name != "" && string(a.Spec.Gateway) != b.Name {
			continue
		}
		if p.Reference(a.Namespace, target(a).Namespace) {
			continue
		}
		s := a.Status
		s.Mappings = nil
		s.Decisions = nil
		s.ObservedGeneration = a.Generation
		s.Reason = "ReferenceDenied"
		s.Eligible = "False"
		if p == nil {
			s.Reason = "PolicyUnknown"
			s.Eligible = "Unknown"
		}
		if !reflect.DeepEqual(a.Status, s) {
			a.Status = s
			_ = e.Client.Status().Update(ctx, a)
		}
	}
}
