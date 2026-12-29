package controller

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	auth "k8s.io/api/authentication/v1"
	coord "k8s.io/api/coordination/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

var errSync = errors.New("cache not ready")

const (
	byGateway    = "spec.gateway"
	byService    = "spec.serviceRef"
	byEndpoint   = "endpoint"
	bySecret     = "credentials"
	byCA         = "ca"
	PolicyName   = "external-nat-policy"
	SnapshotName = "external-nat-policy-snapshot"
)

func Endpoint(s api.NATGatewaySpec) string {
	h := strings.ToLower(strings.TrimSuffix(string(s.Host), "."))
	if ip, e := netip.ParseAddr(h); e == nil {
		h = ip.Unmap().String()
	}
	port := 443
	if s.Port != nil {
		port = int(*s.Port)
	}
	return net.JoinHostPort(h, strconv.Itoa(port))
}
func NewManager(cfg *rest.Config, ns, probe string, w webhook.Server) (ctrl.Manager, error) {
	s := runtime.NewScheme()
	if err := auth.AddToScheme(s); err != nil {
		return nil, err
	}
	s.AddKnownTypes(claimGV, &VIPReservationClaim{}, &VIPReservationClaimList{})
	meta.AddToGroupVersion(s, claimGV)
	if err := api.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := coord.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := core.AddToScheme(s); err != nil {
		return nil, err
	}
	local := cache.ByObject{Namespaces: map[string]cache.Config{ns: {}}}
	m, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: s, WebhookServer: w, HealthProbeBindAddress: probe, Metrics: server.Options{BindAddress: "0"}, Cache: cache.Options{ReaderFailOnMissingInformer: true, ByObject: map[client.Object]cache.ByObject{&core.Secret{}: local, &core.ConfigMap{}: local}}})
	if err != nil {
		return nil, err
	}
	if err := m.AddHealthzCheck("live", healthz.Ping); err != nil {
		return nil, err
	}
	return &runtimeManager{Manager: m}, nil
}

type runtimeManager struct {
	ctrl.Manager
	writer *writer
}

// Run keeps the manager (including cache, webhook and Lease renewal) alive
// during a planned drain. A manager failure still cancels its own runnables.
func Run(ctx context.Context, m ctrl.Manager) error {
	r, ok := m.(*runtimeManager)
	if !ok || r.writer == nil {
		return m.Start(ctx)
	}
	w := r.writer
	w.shutdown = ctx.Done()
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		w.drain(run)
		cancel()
	})
	defer stop()
	if err := m.Start(run); err != nil {
		return err
	}
	if w.failed.Load() {
		return errSync
	}
	return nil
}

type Batch struct {
	CleanupOnly bool
	Name        string
	Gateway     *api.NATGateway
	Mappings    []api.NATMapping
	Actions     []api.NATGatewayAction
}
type Process func(context.Context, Batch) (time.Duration, error)

func Setup(m ctrl.Manager, ns string, ready healthz.Checker, run Process) error {
	return setup(m, ns, ready, nil, run)
}
func setup(m ctrl.Manager, ns string, ready healthz.Checker, e *Engine, run Process) error {
	if r, ok := m.(*runtimeManager); ok && e != nil {
		r.writer = e.writer
	}
	// Register every informer before the readiness barrier takes its snapshot.
	objects := []client.Object{&core.Service{}}
	for _, kind := range []string{"Secret", "ConfigMap"} {
		o := new(meta.PartialObjectMetadata)
		o.SetGroupVersionKind(core.SchemeGroupVersion.WithKind(kind))
		objects = append(objects, o)
	}
	for _, o := range objects {
		if _, err := m.GetCache().GetInformer(context.Background(), o, cache.BlockUntilSynced(false)); err != nil {
			return err
		}
	}
	var synced atomic.Bool
	if err := m.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if m.GetCache().WaitForCacheSync(ctx) {
			synced.Store(true)
		}
		<-ctx.Done()
		synced.Store(false)
		return nil
	})); err != nil {
		return err
	}
	cacheReady := func(r *http.Request) error {
		if !synced.Load() {
			return errSync
		}
		return nil
	}
	if e == nil {
		if err := m.AddReadyzCheck("dependencies", func(r *http.Request) error {
			if err := cacheReady(r); err != nil {
				return err
			}
			return ready(r)
		}); err != nil {
			return err
		}
	} else {
		if err := m.AddReadyzCheck("cache", cacheReady); err != nil {
			return err
		}
		if err := m.AddReadyzCheck("tls", e.admissionGate.tls); err != nil {
			return err
		}
		if err := m.AddReadyzCheck("admission", func(r *http.Request) error {
			return e.admissionGate.route(r.Context())
		}); err != nil {
			return err
		}
	}
	for _, idx := range []struct {
		obj   client.Object
		field string
		value func(client.Object) string
	}{
		{&api.NATMapping{}, byGateway, func(o client.Object) string { return string(o.(*api.NATMapping).Spec.Gateway) }},
		{&api.NATGatewayAction{}, byGateway, func(o client.Object) string { return string(o.(*api.NATGatewayAction).Spec.Gateway) }},
		{&api.NATMapping{}, byService, func(o client.Object) string {
			r := o.(*api.NATMapping).Spec.ServiceRef
			n := string(r.Namespace)
			if n == "" {
				n = o.GetNamespace()
			}
			return n + "/" + string(r.Name)
		}},
		{&api.NATGateway{}, byEndpoint, func(o client.Object) string { return Endpoint(o.(*api.NATGateway).Spec) }},
		{&api.NATGateway{}, bySecret, func(o client.Object) string { return string(o.(*api.NATGateway).Spec.CredentialsRef) }},
		{&api.NATGateway{}, byCA, func(o client.Object) string { return string(o.(*api.NATGateway).Spec.CARef) }},
	} {
		if err := m.GetFieldIndexer().IndexField(context.Background(), idx.obj, idx.field, func(o client.Object) []string { return []string{idx.value(o)} }); err != nil {
			return err
		}
	}
	c := m.GetClient()
	route := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var out []reconcile.Request
		add := func(n string) {
			if n != "" {
				out = append(out, reconcile.Request{NamespacedName: client.ObjectKey{Name: n}})
			}
		}
		gateways := func(opts ...client.ListOption) {
			var list api.NATGatewayList
			if c.List(ctx, &list, opts...) == nil {
				for _, g := range list.Items {
					add(g.Name)
				}
			}
		}
		mappings := func(opts ...client.ListOption) {
			var list api.NATMappingList
			if c.List(ctx, &list, opts...) == nil {
				for _, a := range list.Items {
					add(string(a.Spec.Gateway))
				}
			}
		}
		switch x := o.(type) {
		case *VIPReservationClaim:
			gateways()
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: PolicyName}})
		case *api.NATMapping:
			add(string(x.Spec.Gateway))
		case *api.NATGatewayAction:
			add(string(x.Spec.Gateway))
		case *api.NATGateway:
			add(x.Name)
			gateways(client.MatchingFields{byEndpoint: Endpoint(x.Spec)})
		case *core.Service:
			mappings(client.MatchingFields{byService: client.ObjectKeyFromObject(x).String()})
		default:
			if o.GetNamespace() != ns {
				return nil
			}
			if o.GetObjectKind().GroupVersionKind().Kind == "Secret" {
				add(o.GetAnnotations()[purpose])
				gateways(client.MatchingFields{bySecret: o.GetName()})
			} else if o.GetName() == PolicyName || o.GetName() == SnapshotName {
				out = append(out, reconcile.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: PolicyName}})
				gateways()
				mappings()
			} else if strings.HasPrefix(o.GetName(), roundEvidencePrefix) {
				// Evidence is read and matched against the live round by the writer.
				gateways()
			} else {
				gateways(client.MatchingFields{byCA: o.GetName()})
			}
		}
		return out
	})
	changed := builder.WithPredicates(predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		a, b := e.ObjectOld, e.ObjectNew
		if g, ok := a.(*api.NATGateway); ok {
			u, v := g.Status, b.(*api.NATGateway).Status
			if u.ConfirmedBy != v.ConfirmedBy || u.Paused != v.Paused || u.Retired != v.Retired || u.Retiring != v.Retiring || u.DeviceRetiring != v.DeviceRetiring || !reflect.DeepEqual(u.ExternalIPGroups, v.ExternalIPGroups) || !reflect.DeepEqual(u.Frozen, v.Frozen) {
				return true
			}
		}
		return a.GetGeneration() != b.GetGeneration() || a.GetUID() != b.GetUID() || !a.GetDeletionTimestamp().Equal(b.GetDeletionTimestamp())
	}})
	skip := true
	builderCtrl := ctrl.NewControllerManagedBy(m).Named("natgateway").WithOptions(controller.Options{MaxConcurrentReconciles: 4, SkipNameValidation: &skip}).
		Watches(&api.NATGateway{}, route, changed).Watches(&api.NATGatewayAction{}, route, changed).Watches(&api.NATMapping{}, route, changed).
		Watches(&core.Service{}, route, builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		WatchesMetadata(&core.Secret{}, route).WatchesMetadata(&core.ConfigMap{}, route)
	if e != nil && e.ClaimAccess {
		events, err := watchClaims(m, &e.claimSynced, e.Controller)
		if err != nil {
			return err
		}
		builderCtrl.WatchesRawSource(source.Channel(events, route))
	}
	return builderCtrl.
		Complete(reconcile.Func(func(ctx context.Context, r ctrl.Request) (ctrl.Result, error) {
			if cacheReady(nil) != nil || e == nil && ready(nil) != nil {
				return ctrl.Result{RequeueAfter: time.Second}, nil
			}
			if r.Namespace != "" {
				return processReady(ctx, e, Batch{}, run)
			}
			b := Batch{Name: r.Name}
			g := new(api.NATGateway)
			if err := c.Get(ctx, r.NamespacedName, g); err == nil {
				b.Gateway = g
			} else if client.IgnoreNotFound(err) != nil {
				return ctrl.Result{}, err
			}
			var requests api.NATMappingList
			var actions api.NATGatewayActionList
			for _, l := range []client.ObjectList{&requests, &actions} {
				if err := c.List(ctx, l, client.MatchingFields{byGateway: r.Name}); err != nil {
					return ctrl.Result{}, err
				}
			}
			b.Mappings = requests.Items
			b.Actions = actions.Items
			return processReady(ctx, e, b, run)
		}))
}

func processReady(ctx context.Context, e *Engine, b Batch, run Process) (ctrl.Result, error) {
	var failures uint64
	if e != nil {
		// Preserve initial admission confirmation for cleanup after takeover.
		// A confirmed standby need not probe the route for every queued key.
		if e.writer != nil && !e.writer.accepting() {
			if !e.admissionGate.confirmed.Load() {
				e.admissionAllowed(ctx)
			}
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		failures = e.admissionGate.failures.Load()
		b.CleanupOnly = !e.admissionAllowed(ctx)
		if b.CleanupOnly && !e.admissionGate.confirmed.Load() {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}
	after, err := run(ctx, b)
	if err == nil && e != nil && failures != e.admissionGate.failures.Load() {
		// Retry even idle keys after a failure here or at the write barrier.
		retry := time.Second
		if b.CleanupOnly {
			retry = 5 * time.Second
		}
		if after <= 0 || after > retry {
			after = retry
		}
	}
	if err == nil && after <= 0 && (b.Gateway != nil || len(b.Mappings)+len(b.Actions) > 0) {
		after = 5 * time.Minute
	}
	return ctrl.Result{RequeueAfter: after}, err
}
