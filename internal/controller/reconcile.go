package controller

import (
	"context"
	"errors"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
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
	Namespace, Controller string
	History               History
	OnPlans               func(string, []mapping.Plan)
}

func Wire(m ctrl.Manager, o Options) error {
	e := &Engine{Store: &Store{Reader: m.GetAPIReader(), Writer: m.GetClient(), Namespace: o.Namespace}, Client: m.GetClient()}
	if o.History != nil {
		e.Risk = func(n string) bool { return len(o.History.Prior(n)) > 0 }
	}
	w := m.GetWebhookServer()
	w.Register("/validate", &admission.Webhook{Handler: check.Hook{Reader: e.Reader, Controller: o.Controller, Protect: e.protect, Policy: func(ctx context.Context) *mapping.Policy { return e.Read(ctx).Policy }}})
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
func (e *Engine) process(ctx context.Context, b Batch, o Options) (time.Duration, error) {
	snap := e.sync(ctx, func(s Snapshot) bool { return o.History == nil || o.History.CanReplace(s) })
	if b.Name == "" {
		if !snap.Current && snap.Source != "" {
			return 30 * time.Second, nil
		}
		return 0, nil
	}
	in := mapping.Input{Gateway: b.Gateway, Current: snap.Current, PolicyVersion: snap.Version}
	if o.History != nil {
		in.Old = o.History.Prior(b.Name)
	}
	g := b.Gateway
	usable := false
	retry := false
	var refs authVersions
	after := time.Duration(0)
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
		in.Facts, err = e.readRound(ctx, g, in.Requests, &refs)
		if (err != nil || !refs.current(ctx, e, g)) && !fallback() {
			return 0, errSync
		}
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
	in.Now = time.Now()
	plans := in.Plans()
	if !e.current(ctx, b, in, snap, usable) || !refs.current(ctx, e, g) {
		return 0, errSync
	}
	for _, r := range in.Requests {
		status := mapping.Public(r, plans)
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
