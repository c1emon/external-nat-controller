//go:build integration

package controller

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func setupDevice(t *testing.T, c client.Client, cfg gateway.Config, cred gateway.Credentials) *api.NATGateway {
	t.Helper()
	return namedDevice(t, c, cfg, cred, "edge", "api")
}

func namedDevice(t *testing.T, c client.Client, cfg gateway.Config, cred gateway.Credentials, name, secret string) *api.NATGateway {
	t.Helper()
	ctx := t.Context()
	p := api.GroupVersion.Group + "/"
	sec := &core.Secret{
		ObjectMeta: meta.ObjectMeta{Name: secret, Namespace: "default", Annotations: map[string]string{
			p + "provider": cred.Provider, p + "host": cred.Host, p + "port": strconv.Itoa(int(cred.Port)), p + "ca-ref": cred.CARef,
			p + "tls-server-name": cred.TLSServerName,
		}},
		Type: core.SecretTypeBasicAuth, StringData: map[string]string{"username": cred.Username, "password": cred.Password},
	}
	must(t, c.Create(ctx, sec))
	must(t, c.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: cfg.CARef, Namespace: "default"}, Data: map[string]string{"ca.crt": string(cfg.CAPEM)}}))
	port := int32(cfg.Port)
	all := []intstr.IntOrString{intstr.FromString("*")}
	return &api.NATGateway{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: api.NATGatewaySpec{
		Provider: cfg.Provider, Host: api.Name(cfg.Host), Port: &port, CARef: api.Name(cfg.CARef),
		Interface: "wan", CredentialsRef: api.Name(secret),
		ExternalIPGroups: []api.ExternalIPGroup{{Name: "public", Family: "IPv4", Addresses: []api.Name{"203.0.113.10"}}},
		Policies: []api.Policy{{
			AllowedNamespaces: []api.Name{"*"}, AllowedVIPCIDRs: []api.Name{"*"}, AllowedExternalIPGroups: []string{"public"},
			AllowedProtocols: []string{"TCP"}, AllowedModes: []string{"DNAT"}, AllowedExternalPorts: all, AllowedServicePorts: all,
		}},
	}}
}

func fixture(t *testing.T, mode string) (*Engine, *api.NATGateway, *api.NATMapping, inventory, mapping.Plan, *gatewaytest.Device) {
	t.Helper()
	return interceptedFixture(t, mode, nil)
}

func interceptedFixture(t *testing.T, mode string, intercept func(http.ResponseWriter, *http.Request, http.Handler) bool) (*Engine, *api.NATGateway, *api.NATMapping, inventory, mapping.Plan, *gatewaytest.Device) {
	t.Helper()
	e, g, a, db, p, d := unpreparedFixture(t, mode, intercept)
	must(t, e.prepareReservation(t.Context(), db, a, p, func() bool { return true }))
	return e, g, a, db, p, d
}

// The controller always uses its ServiceAccount. Only explicit test setup
// and LB simulation may access the separate admin client.
type fixtureClient struct {
	client.Client
	admin client.Client
}

func fixtureAdmin(e *Engine) client.Client { return e.Client.(fixtureClient).admin }

// Low-level fixtures submit only the entries already in their journal.
func (e *Engine) submit(ctx context.Context, cl *gateway.Client, g *api.NATGateway, db inventory, a *api.NATMapping, v *responsibility, f mapping.Facts, current func() bool) error {
	s := submission{app: a, entry: v, slots: int64(len(db[v.Owner.MappingUID].Entries))}
	return e.submitSet(ctx, cl, g, db, []submission{s}, f, current)
}

// Keep the lease renewer on its original client while injecting failed replies.
func withTestWriter(e *Engine, w client.Writer) *Engine {
	engine := &Engine{writer: e.writer, Client: e.Client, Store: &Store{
		Reader: e.Reader, Writer: w, Namespace: e.Namespace, Controller: e.Controller, ClaimAccess: e.ClaimAccess,
	}}
	engine.claimSynced.Store(e.claimSynced.Load())
	return engine
}

// Direct controller tests use the same snapshot, API identity and lease
// checks as Wire. Only the stream is simulated after the initial List.
// TestClosedLoop runs the actual manager and interrupts the real Watch.
func fixtureEngine(t *testing.T, mode string) *Engine {
	t.Helper()
	claims := mode == "Cooperative"
	cfg, admin := localAPIAt(t, "", claims)
	seedSnapshot(t, admin, false)
	conf := fixtureManagerConfig(t, cfg, claims)
	controller, err := client.New(conf, client.Options{Scheme: admin.Scheme()})
	must(t, err)
	e := &Engine{Store: &Store{Reader: controller, Writer: controller, Namespace: "default", Controller: fixtureController, ClaimAccess: claims}, Client: fixtureClient{controller, admin}}
	ctx := t.Context()
	must(t, admin.Create(ctx, &core.ConfigMap{ObjectMeta: meta.ObjectMeta{Name: PolicyName, Namespace: e.Namespace}, Data: map[string]string{"policy.yaml": fixturePolicy(mode)}}))
	eventually(t, "commit test policy", func() bool { return e.sync(ctx, func(Snapshot) bool { return true }).Current })
	if claims {
		must(t, e.Reader.List(ctx, &VIPReservationClaimList{}))
		e.claimSynced.Store(true)
	}
	e.writer = &writer{Store: e.Store}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- e.writer.Start(run) }()
	t.Cleanup(func() { cancel(); must(t, <-done) })
	eventually(t, "lease", func() bool {
		_, leave, err := e.writer.enter(ctx)
		if err != nil {
			return false
		}
		leave()
		return true
	})
	return e
}

func unpreparedFixture(t *testing.T, mode string, intercept func(http.ResponseWriter, *http.Request, http.Handler) bool) (*Engine, *api.NATGateway, *api.NATMapping, inventory, mapping.Plan, *gatewaytest.Device) {
	t.Helper()
	e := fixtureEngine(t, mode)
	c, ctx := e.Client, t.Context()
	d := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == gateway.Root+"apply" {
			var live api.NATGateway
			db, err := e.recover(req.Context())
			found := false
			for _, r := range db {
				for _, v := range r.Entries {
					if v.Op != nil && v.Op.Pending && c.Get(req.Context(), client.ObjectKey{Name: r.Gateway}, &live) == nil && live.Status.PendingRound == v.Op.Round && v.Op.Term == e.writer.term {
						found = true
					}
				}
			}
			if err != nil || !found {
				t.Error("missing write registration")
			}
		}
		if intercept != nil && intercept(w, req, d) {
			return
		}
		d.ServeHTTP(w, req)
	}))
	g := setupDevice(t, c, cfg, auth)
	must(t, c.Create(ctx, g))
	must(t, e.mark(ctx, g, true))
	identity(g)
	g.Status.ConfirmedBy = "test"
	must(t, c.Status().Update(ctx, g))
	a := &api.NATMapping{ObjectMeta: meta.ObjectMeta{Name: "demo", Namespace: "default"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: "web"}, Mappings: []api.MappingGroup{{}}}}
	must(t, c.Create(ctx, a))
	db := inventory{}
	must(t, e.start(ctx, a, g, db, 1))
	owner := mapping.Owner{MappingUID: string(a.UID), GatewayUID: string(g.UID), ServiceUID: "web", Class: fixtureLBClass, GroupID: g.Status.ExternalIPGroups[0].GroupID}
	m, err := mapping.Identify(owner, gateway.Mapping{Interface: "wan", Mode: "DNAT", Family: "IPv4", AddressType: "Static", ExternalAddress: "203.0.113.10", TargetAddress: "192.0.2.1", Protocol: "TCP", TargetPort: 443, ExternalPort: 8443})
	must(t, err)
	p := mapping.Plan{Action: mapping.Add, PolicyVersion: "1", Candidate: mapping.Candidate{Mapping: m, Owner: owner, Reservation: mode, Group: "public"}}
	return e, g, a, db, p, d
}

type history struct {
	mu    sync.Mutex
	old   []mapping.Prior
	plans []mapping.Plan
}

func (h *history) Prior(string) []mapping.Prior {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.old)
}

func (h *history) CanReplace(Snapshot) bool { return len(h.Prior("")) == 0 }
func (h *history) record(n string, p []mapping.Plan) {
	if n == "edge" {
		h.mu.Lock()
		h.plans = p
		h.mu.Unlock()
	}
}

func (h *history) find(action string) (mapping.Plan, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.plans {
		if p.Action == action {
			return p, true
		}
	}
	return mapping.Plan{}, false
}
