//go:build integration

package controller

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	coord "k8s.io/api/coordination/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	eventclient "k8s.io/client-go/kubernetes/typed/events/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestManagedRuntime(t *testing.T) {
	for _, scenario := range []string{"drain", "lost-write", "lost-read"} {
		t.Run(scenario, func(t *testing.T) { exerciseManagedRuntime(t, scenario) })
	}
}

func exerciseManagedRuntime(t *testing.T, scenario string) {
	ctx := t.Context()
	admin, c := localAPI(t)
	admin.QPS, admin.Burst = 500, 500
	seedSnapshot(t, c, false)
	cfg := fixtureManagerConfig(t, admin, false)
	options := Options{Namespace: "default", Controller: fixtureController, ManagedGateway: "edge"}
	if scenario == "drain" {
		m, err := NewManager(cfg, "default", "0", nil)
		must(t, err)
		invalid := options
		invalid.Controller = "different-user"
		if err := Wire(m, invalid); err == nil || !strings.Contains(err.Error(), "identity mismatch") {
			t.Fatal("expected rejection of mismatched API identity")
		}
	}

	// Buffer the entire request before blocking. The simulated device can
	// commit it even after the client has disconnected on loss of the Lease.
	d := gatewaytest.New()
	var blocked atomic.Bool
	var writes atomic.Int32
	received, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	config, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apply := r.URL.Path == gateway.Root+"apply"
		if apply {
			writes.Add(1)
		}
		if (apply || scenario == "lost-read") && blocked.CompareAndSwap(false, true) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error("incomplete device request")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			close(received)
			<-release
			defer close(ended)
		}
		d.ServeHTTP(w, r)
	}))
	defer unblock()
	g := setupDevice(t, c, config, auth)
	other := gatewaytest.New()
	otherConfig, otherAuth := gatewaytest.TLS(t, other)
	otherConfig.CARef, otherAuth.CARef = "other-ca", "other-ca"
	unselected := namedDevice(t, c, otherConfig, otherAuth, "aaa", "other-secret")
	must(t, c.Create(ctx, unselected))
	foreign := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "wrong-target"}, Spec: api.NATGatewayActionSpec{Gateway: "aaa", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(fresh())}}
	if scenario == "drain" {
		must(t, c.Create(ctx, foreign))
	}
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: "default", Name: PolicyName}, Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}}))

	var metrics []string
	start := func(installHook bool) (context.CancelFunc, func() error) {
		t.Helper()
		var opts envtest.WebhookInstallOptions
		w := installFor(t, &opts, fixtureController)
		probe, err := net.Listen("tcp4", "127.0.0.1:0")
		must(t, err)
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		must(t, err)
		probeAddress := probe.Addr().String()
		must(t, probe.Close())
		m, err := NewManager(cfg, "default", probeAddress, w)
		must(t, err)
		options.MetricsAddress = l.Addr().String()
		metrics = append(metrics, "http://"+options.MetricsAddress+"/metrics")
		must(t, l.Close())
		must(t, Wire(m, options))
		run, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- Run(run, m) }()
		wait := sync.OnceValue(func() error {
			select {
			case err := <-done:
				return err
			case <-time.After(15 * time.Second):
				t.Fatal("manager failed to stop")
				return nil
			}
		})
		t.Cleanup(func() { cancel(); _ = wait() })
		eventually(t, "manager webhook", func() bool { return w.StartedChecker()(nil) == nil })
		eventually(t, "liveness before admission", func() bool {
			res, err := (&http.Client{Timeout: time.Second}).Get("http://" + probeAddress + "/healthz")
			if err != nil {
				return false
			}
			defer res.Body.Close()
			return res.StatusCode == http.StatusOK
		})
		if installHook {
			must(t, opts.Install(admin))
			eventually(t, "API server admission", func() bool {
				return probeAdmission(ctx, m.GetClient(), options.Namespace) == nil
			})
		}
		return cancel, wait
	}
	leaseKey := client.ObjectKey{Namespace: "default", Name: "external-nat-writer"}
	var lease coord.Lease
	leased := func() bool { return c.Get(ctx, leaseKey, &lease) == nil && lease.Spec.HolderIdentity != nil }
	cancel, wait := start(false)
	eventually(t, "primary", leased)
	primary := lease.UID
	// Only the standby's webhook is registered with the API server.
	stopStandby, waitStandby := start(true)
	scrape := func(index int) string {
		res, err := (&http.Client{Timeout: time.Second}).Get(metrics[index])
		if err != nil {
			return ""
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != 200 {
			return ""
		}
		return string(data)
	}
	eventually(t, "writer and standby metrics", func() bool {
		return strings.Contains(scrape(0), "external_nat_writer_active 1\n") && strings.Contains(scrape(1), "external_nat_writer_active 0\n")
	})
	if scenario == "drain" {
		eventually(t, "reject pre-existing unstarted action", func() bool {
			return c.Get(ctx, client.ObjectKeyFromObject(foreign), foreign) == nil && completed(foreign.Status) && foreign.Status.Reason == "UnmanagedGateway"
		})
		must(t, c.Delete(ctx, foreign))
		wrong := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "new-wrong-target"}, Spec: foreign.Spec}
		if err := c.Create(ctx, wrong); err == nil || !strings.Contains(err.Error(), "invalid or protected external NAT resource") {
			t.Fatal("expected admission denial for an unselected gateway action")
		}
	}

	svc := &core.Service{ObjectMeta: meta.ObjectMeta{Name: "web", Namespace: "default"}, Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Ports: []core.ServicePort{{Port: 443}}}}
	must(t, c.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "192.0.2.1"}}
	must(t, c.Status().Update(ctx, svc))
	port := intstr.FromInt(8443)
	app := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "demo", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
	must(t, c.Create(ctx, app))
	must(t, c.Create(ctx, g))
	refresh := func() bool { return c.Get(ctx, client.ObjectKey{Name: "edge"}, g) == nil }
	if scenario != "lost-read" {
		eventually(t, "capabilities", func() bool { return refresh() && g.Status.ConfirmationID != "" })
		must(t, c.Create(ctx, &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}))
	}
	select {
	case <-received:
	case <-time.After(15 * time.Second):
		t.Fatal("device request never arrived")
	}
	if !leased() || lease.UID != primary || !refresh() || g.Status.PendingRound == "" {
		t.Fatal("missing primary or durable round")
	}
	round := g.Status.PendingRound
	before := len(d.Calls())
	if scenario == "drain" {
		cancel()
		rv := lease.ResourceVersion
		eventually(t, "renewal during planned drain", func() bool { return leased() && lease.UID == primary && lease.ResourceVersion != rv })
		unblock()
		must(t, wait())
		eventually(t, "standby elected after Lease release", func() bool { return leased() && lease.UID != primary })
	} else {
		// Delete the Lease while the request is in flight, then allow the
		// device to finish only after the old manager has actually exited.
		must(t, c.Delete(ctx, &lease, client.Preconditions{UID: &primary}))
		if wait() == nil {
			t.Fatal("lost lease reported a clean shutdown")
		}
		eventually(t, "takeover retains interrupted round", func() bool {
			return refresh() && g.Status.PendingRound == round && (scenario == "lost-read" && g.Status.Reason == "UnverifiedRound" || scenario == "lost-write" && g.Status.Isolation != nil)
		})
		eventually(t, "new writer reports interrupted round", func() bool {
			return strings.Contains(scrape(1), "external_nat_gateway_pending_round 1\n")
		})
		if scenario == "lost-write" {
			confirm := func(name, id string) *api.NATGatewayAction {
				a := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmIsolation", IncidentID: api.ActionID(id)}}
				must(t, c.Create(ctx, a))
				return a
			}
			stale := confirm("stale", fresh())
			eventually(t, "stale isolation rejected", func() bool {
				return c.Get(ctx, client.ObjectKeyFromObject(stale), stale) == nil && stale.Status.Reason == "StaleIsolation"
			})
			current := confirm("current", g.Status.Isolation.ID)
			eventually(t, "confirmation alone cannot close round", func() bool {
				return refresh() && g.Status.Isolation != nil && g.Status.Isolation.ConfirmedBy == string(current.UID) && g.Status.Reason == "UnverifiedRound"
			})
		}
		if len(d.Calls()) != before || g.Status.PendingRound != round {
			t.Fatal("device accessed without evidence")
		}
		unblock()
		<-ended
		if len(d.Calls()) != before+1 {
			t.Fatal("unexpected device traffic during takeover")
		}
		deadline := time.Now().Add(3 * time.Second)
		immutable := true
		proof := &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Namespace: "default", Name: "external-nat-round-" + round}, Immutable: &immutable, Data: map[string]string{
			"gatewayUID": string(g.UID), "connection": g.Status.Connection, "term": g.Status.RoundTerm, "round": round, "ended": "true", "allUntil": deadline.Format(time.RFC3339Nano), "writeUntil": "none",
		}}
		must(t, c.Create(ctx, proof))
		eventually(t, "verified closure preserves backoff", func() bool {
			return refresh() && g.Status.Isolation == nil && g.Status.PendingRound == "" && !until(g.Status.AllUntil).Before(deadline)
		})
		if scenario == "lost-read" {
			eventually(t, "read recovery", func() bool { return refresh() && g.Status.ConfirmationID != "" && len(d.Calls()) > before+1 })
		}
	}
	if scenario != "lost-read" {
		eventually(t, "verified delivery", func() bool {
			return c.Get(ctx, client.ObjectKeyFromObject(app), app) == nil && len(app.Status.Mappings) == 1 && len(app.Status.Mappings[0].Endpoints) == 1 && app.Status.Mappings[0].Endpoints[0].RuntimeVerified == "True"
		})
	}
	eventually(t, "new writer publishes gateway metrics", func() bool {
		data := scrape(1)
		return strings.Contains(data, "external_nat_writer_active 1\n") && strings.Contains(data, "external_nat_gateway_pending_round 0\n") && strings.Contains(data, "external_nat_gateway_request_duration_seconds_count")
	})
	if scenario == "drain" {
		events, err := eventclient.NewForConfig(admin)
		must(t, err)
		eventually(t, "published action event", func() bool {
			list, err := events.Events("default").List(ctx, meta.ListOptions{})
			if err != nil {
				return false
			}
			for _, ev := range list.Items {
				if ev.ReportingController == "external-nat-controller" && ev.Regarding.Name == "confirm" && ev.Reason == "ActionSucceeded" {
					return true
				}
			}
			return false
		})
	}
	stopStandby()
	must(t, waitStandby())
	if len(other.Calls()) != 0 || scenario == "lost-read" && writes.Load() != 0 || scenario != "lost-read" && writes.Load() != 1 {
		t.Fatalf("unexpected traffic: unselected=%d writes=%d", len(other.Calls()), writes.Load())
	}
}

func TestSelectionRetainsMappingProtection(t *testing.T) {
	_, c := localAPI(t)
	ctx := t.Context()
	a := &api.NATMapping{
		ObjectMeta: meta.ObjectMeta{Name: "old", Namespace: "default", Finalizers: []string{finalizer}},
		Spec:       api.NATMappingSpec{Gateway: "previous", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{}}},
	}
	must(t, c.Create(ctx, a))
	must(t, c.Delete(ctx, a))
	e := &Engine{Store: &Store{Reader: c, Namespace: "default"}}
	if _, err := e.recoverFor(ctx, "edge"); err != errGatewaySelection {
		t.Fatal("selection left an old finalizer behind", err)
	}
	_, err := e.recoverFor(ctx, "previous")
	must(t, err)
}
