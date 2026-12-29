//go:build integration

package controller

import (
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	core "k8s.io/api/core/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/rest"
	"net/http"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Interrupt only the Claim stream. Direct GET and LIST remain available.
type claimWatchFault struct {
	blocked, denied atomic.Bool
	stream          atomic.Pointer[context.CancelFunc]
}

type watchTransport struct {
	http.RoundTripper
	*claimWatchFault
}

func (w watchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/vipreservationclaims") && req.URL.Query().Get("watch") == "true" {
		if w.blocked.Load() {
			w.denied.Store(true)
			return nil, context.Canceled
		}
		ctx, cancel := context.WithCancel(req.Context())
		w.stream.Store(&cancel)
		req = req.Clone(ctx)
	}
	return w.RoundTripper.RoundTrip(req)
}

// Start successive managers against the same isolated API and journals.
// The installation client stays separate from the manager identity.
func startLabManager(t *testing.T, admin, cfg *rest.Config, o Options) func() {
	t.Helper()
	var opts envtest.WebhookInstallOptions
	w := installFor(t, &opts, o.Controller)
	m, err := NewManager(cfg, o.Namespace, "0", w)
	must(t, err)
	must(t, Wire(m, o))
	run, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Run(run, m) }()
	stop := sync.OnceFunc(func() { cancel(); must(t, <-done) })
	t.Cleanup(stop)
	must(t, opts.Install(admin))
	eventually(t, "webhook", func() bool { return w.StartedChecker()(nil) == nil })
	// The API server may still cache the old webhook endpoint after a
	// restart. Require the hook's own denial, not just a listening socket.
	eventually(t, "NAT admission through API server", func() bool {
		port := intstr.FromInt(8443)
		probe := &api.NATMapping{
			ObjectMeta: meta.ObjectMeta{Name: "admission-probe", Namespace: o.Namespace, Finalizers: []string{finalizer}},
			Spec:       api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}},
		}
		err := m.GetClient().Create(run, probe, client.DryRunAll)
		return err != nil && strings.Contains(err.Error(), "invalid or protected external NAT resource")
	})
	return stop
}

func TestClosedLoop(t *testing.T) {
	for _, mode := range []string{"Independent", "Cooperative"} {
		t.Run(mode, func(t *testing.T) {
			claims := mode == "Cooperative"
			cfg, c := localAPIAt(t, "", claims)
			seedSnapshot(t, c, false)
			ctx := t.Context()
			cfg.QPS = 500
			cfg.Burst = 500
			var lb client.Client
			if claims {
				installClaimPolicy(t, cfg, c)
				lb = simulatedLB(t, cfg, c)
			}
			controllerCfg := fixtureManagerConfig(t, cfg, claims)
			var fault claimWatchFault
			if claims {
				controllerCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return watchTransport{rt, &fault} })
			}
			d := gatewaytest.New()
			var offline, loseDelete atomic.Bool
			var failed atomic.Int32
			config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if offline.Load() {
					failed.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				// Lose a committed deletion response and prevent readback until
				// the test has inspected the pending operation and Claim.
				if r.URL.Path == gateway.Root+"apply" && loseDelete.CompareAndSwap(true, false) {
					offline.Store(true)
					d.DropNextApply()
				}
				d.ServeHTTP(w, r)
			}))
			g := setupDevice(t, c, config, auth)
			start := func() func() {
				return startLabManager(t, cfg, controllerCfg, Options{Namespace: "default", Controller: fixtureController, ClaimAccess: claims, ManagedGateway: "edge"})
			}
			stop := start()
			must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: "default"}, Data: map[string]string{"policy.yaml": fixturePolicy(mode)}}))
			ext := intstr.FromInt(8443)
			app := func(n string) *api.NATMapping {
				return &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: n, Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &ext}}}}
			}
			a := app("demo")
			must(t, c.Create(ctx, a))
			get := func(x *api.NATMapping) bool { return c.Get(ctx, client.ObjectKeyFromObject(x), x) == nil }
			count := func() int {
				n := 0
				for _, s := range d.Calls() {
					if s == "apply" {
						n++
					}
					if s == "resume" {
						t.Fatal("resume")
					}
				}
				return n
			}
			defer func() {
				if t.Failed() {
					get(a)
					t.Log(a.Status.Reason, a.Status.Eligible, a.Status.Decisions, len(a.Status.Mappings), hasNATFinalizer(a), a.Status.StartedUID != "", count(), len(d.Calls()))
				}
			}()
			eventually(t, "waiting", func() bool { return get(a) && a.Status.Reason == "WaitingService" })
			svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
			class := fixtureLBClass
			if claims {
				svc.Spec.LoadBalancerClass = &class
			}
			must(t, c.Create(ctx, svc))
			svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
			must(t, c.Status().Update(ctx, svc))
			must(t, c.Create(ctx, g))
			eventually(t, "gateway", func() bool {
				return c.Get(ctx, client.ObjectKey{Name: g.Name}, g) == nil && hasNATFinalizer(g) && g.Status.ConfirmationID != ""
			})
			if mode == "Independent" {
				d.DropNextApply()
			}
			must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
			var x VIPReservationClaim
			reserve := func(intent string) bool {
				var l VIPReservationClaimList
				if c.List(ctx, &l) != nil || len(l.Items) != 1 {
					return false
				}
				x = l.Items[0]
				return x.Spec.Intent == intent
			}
			signal := func(result string, offset int64) {
				if x.Annotations[unstarted] == "v1" {
					seedProtection(t, lb, &x)
					before := x.DeepCopy()
					delete(x.Annotations, unstarted)
					must(t, lb.Patch(ctx, &x, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})))
				}
				writeReceipt(t, lb, &x, result, x.Spec.RequestID, x.Generation+offset)
			}
			if mode == "Cooperative" {
				eventually(t, "reserve", func() bool { return reserve("Reserve") })
				signal("Reserved", 1)
				time.Sleep(400 * time.Millisecond)
				if count() != 0 {
					t.Fatal("wrong version")
				}
				signal("Reserved", 0)
			}
			eventually(t, "verified", func() bool {
				if !get(a) || len(a.Status.Mappings) != 1 || len(a.Status.Mappings[0].Endpoints) != 1 {
					return false
				}
				m := a.Status.Mappings[0]
				ep := m.Endpoints[0]
				return m.TargetPort == 443 && m.ExternalPort == 8443 && ep.Eligible == "True" && ep.ConfigSynced == "True" && ep.Applied == "True" && ep.RuntimeVerified == "True" && ep.LastAppliedAt != "" && ep.LastCheckedAt != ""
			})
			if mode == "Independent" {
				b := app("rival")
				must(t, c.Create(ctx, b))
				eventually(t, "conflict", func() bool {
					return get(b) && len(b.Status.Decisions) == 1 && b.Status.Decisions[0].Reason == "Conflict"
				})
				must(t, c.Delete(ctx, b))
			} else {
				if count() != 1 {
					t.Fatal("replayed")
				}
				oldRequest := x.Spec.RequestID
				fault.blocked.Store(true)
				cancel := fault.stream.Load()
				if cancel == nil {
					t.Fatal("no active Claim stream")
				}
				(*cancel)()
				eventually(t, "Claim watch down", fault.denied.Load)
				if !reserve("Reserve") {
					t.Fatal("lost reservation")
				}
				signal("Invalidated", 0)
				eventually(t, "withdraw through direct GET", func() bool { return count() == 2 })
				if !reserve("Reserve") || x.Spec.RequestID != oldRequest {
					t.Fatal("renewal without watch")
				}
				fault.blocked.Store(false)
				eventually(t, "invalidation withdraws without app deletion", func() bool { return count() == 2 && reserve("Reserve") && x.Spec.RequestID != oldRequest })
			}
			if mode == "Independent" && count() != 1 {
				t.Fatal("replayed")
			}
			wantWrites := 2 // Create and delete demo.
			if mode == "Independent" {
				checkAlternativeVIP(t, c)
				wantWrites += 2 // Create and delete the second mapping.
			}
			must(t, c.Delete(ctx, svc))
			must(t, c.Delete(ctx, a))
			eventually(t, "application cleanup", func() bool { return errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(a), a)) })
			if count() != wantWrites {
				t.Fatal("delete", count())
			}
			if mode == "Cooperative" {
				eventually(t, "release", func() bool { return reserve("Release") })
				oldUID, oldRequest := x.UID, x.Spec.RequestID
				stop()
				stop = start()
				eventually(t, "release after restart", func() bool { return reserve("Release") && x.UID == oldUID && x.Spec.RequestID == oldRequest })
				replacement := app("replacement")
				must(t, c.Create(ctx, replacement))
				svc = &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
				svc.Spec.LoadBalancerClass = &class
				must(t, c.Create(ctx, svc))
				svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
				must(t, c.Status().Update(ctx, svc))
				eventually(t, "blocked replacement", func() bool { return get(replacement) && replacement.Status.StartedUID != "" })
				if !reserve("Release") || x.UID != oldUID || x.Spec.RequestID != oldRequest || count() != 2 {
					t.Fatal("premature reuse")
				}
				signal("Released", 0)
				eventually(t, "new reserve", func() bool { return reserve("Reserve") && x.UID != oldUID && x.Spec.RequestID != oldRequest })
				if count() != 2 {
					t.Fatal("inherited reserve")
				}
				signal("Reserved", 0)
				eventually(t, "replacement verified", func() bool {
					return get(replacement) && len(replacement.Status.Mappings) == 1 && len(replacement.Status.Mappings[0].Endpoints) == 1 && replacement.Status.Mappings[0].Endpoints[0].RuntimeVerified == "True"
				})
				if count() != 3 {
					t.Fatal("replacement count")
				}
				// Simulate loss of the management path after device acceptance.
				// A process restart must not turn Service disappearance into Release.
				activeID := replacement.Status.Mappings[0].MappingID
				activeUID, activeRequest := x.UID, x.Spec.RequestID
				offline.Store(true)
				// Stop between rounds. An unclosed management round requires
				// separate isolation evidence and is tested by the round suite.
				must(t, c.Delete(ctx, svc))
				eventually(t, "cleanup retained offline", func() bool {
					return failed.Load() > 0 && c.Get(ctx, client.ObjectKeyFromObject(g), g) == nil && g.Status.PendingRound == "" && until(g.Status.AllUntil).After(time.Now()) && get(replacement) && replacement.Status.Eligible == "False"
				})
				stop()
				before := failed.Load()
				start()
				eventually(t, "offline after restart", func() bool { return failed.Load() > before })
				if count() != 3 || !reserve("Reserve") || x.UID != activeUID || x.Spec.RequestID != activeRequest || !hasNATFinalizer(&x) {
					t.Fatal("lost protection during outage")
				}
				loseDelete.Store(true)
				offline.Store(false)
				eventually(t, "delete accepted without response", func() bool {
					return offline.Load() && count() == 4 && c.Get(ctx, client.ObjectKey{Name: g.Name}, g) == nil && g.Status.PendingRound == ""
				})
				var saved core.Secret
				must(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: prefix + string(replacement.UID)}, &saved))
				r, err := decode(&saved)
				must(t, err)
				v := r.Entries[activeID]
				if v == nil || v.Op == nil || v.Op.Kind != "Delete" || !v.Op.Pending || v.Withdrawn || !reserve("Reserve") || x.UID != activeUID || x.Spec.RequestID != activeRequest || !hasNATFinalizer(&x) {
					t.Fatal("released before resolving the lost delete response")
				}
				offline.Store(false)
				eventually(t, "verified withdrawal after recovery", func() bool {
					return count() == 4 && reserve("Release") && x.UID == activeUID && x.Spec.RequestID != activeRequest
				})
				signal("Released", 0)
				eventually(t, "released claim removed", func() bool {
					return errors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(&x), &VIPReservationClaim{}))
				})

			}
		})
	}
}

// With demo holding 192.0.2.1:443, both VIPs pass device precheck but
// only one can be selected. Exercise preparation, submission and readback.
func checkAlternativeVIP(t *testing.T, c client.Client) {
	t.Helper()
	ctx := t.Context()
	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "other", Namespace: "default"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443}}}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}, {IP: "192.0.2.2"}}
	must(t, c.Status().Update(ctx, svc))
	ext := intstr.FromInt(9443)
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "alternative", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "other"}, Mappings: []api.MappingGroup{{ExternalPorts: &ext}}}}
	must(t, c.Create(ctx, a))
	key := client.ObjectKeyFromObject(a)
	verified := func() bool {
		if c.Get(ctx, key, a) != nil || len(a.Status.Mappings) != 1 {
			return false
		}
		m := a.Status.Mappings[0]
		return m.TargetAddress == "192.0.2.2" && m.Eligible == "True" && len(m.Endpoints) == 1 && m.Endpoints[0].RuntimeVerified == "True"
	}
	eventually(t, "unused VIP verified", verified)
	originalID := a.Status.Mappings[0].MappingID
	prev := a.DeepCopy()
	a.Spec.Mappings = append(a.Spec.Mappings, a.Spec.Mappings[0])
	must(t, c.Patch(ctx, a, client.MergeFrom(prev)))
	eventually(t, "only the extra copy is rejected", func() bool {
		return verified() && a.Status.Mappings[0].MappingID == originalID && len(a.Status.Decisions) == 2 && a.Status.Decisions[1].Reason == "Duplicate"
	})
	prev = a.DeepCopy()
	a.Spec.Mappings = a.Spec.Mappings[:1]
	must(t, c.Patch(ctx, a, client.MergeFrom(prev)))
	eventually(t, "original remains verified", func() bool {
		return verified() && a.Status.Mappings[0].MappingID == originalID && len(a.Status.Decisions) == 1
	})
	msg := "example.com/Unavailable"
	svc.Status.LoadBalancer.Ingress[1].Ports = []core.PortStatus{{Port: 443, Protocol: "TCP", Error: &msg}}
	must(t, c.Status().Update(ctx, svc))
	eventually(t, "port error preserves ownership", func() bool {
		if c.Get(ctx, key, a) != nil || len(a.Status.Mappings) != 1 {
			return false
		}
		m := a.Status.Mappings[0]
		return m.Reason == "PortError" && m.Eligible == "Unknown" && len(m.Endpoints) == 1 && m.Endpoints[0].RuntimeVerified == "Unknown"
	})
	svc.Status.LoadBalancer.Ingress[1].Ports = nil
	must(t, c.Status().Update(ctx, svc))
	eventually(t, "port recovered without rewrite", verified)
	must(t, c.Delete(ctx, a))
	eventually(t, "alternative removed", func() bool { return errors.IsNotFound(c.Get(ctx, key, a)) })
	must(t, c.Delete(ctx, svc))
}
