//go:build integration && m2

package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const p8bVIP = "10.92.0.40"

func p8bObjects(g *api.NATGateway, n int) (*core.Service, *api.NATMapping) {
	ports := func(first int) intstr.IntOrString {
		if n == 1 {
			return intstr.FromInt(first)
		}
		return intstr.FromString(fmt.Sprintf("%d-%d", first, first+n-1))
	}
	ext, target := ports(20000), ports(30000)
	g.Spec.ExternalIPGroups = []api.ExternalIPGroup{{Name: "public", Family: "IPv4", Addresses: []api.Name{wan}}}
	g.Spec.Policies = []api.Policy{{
		AllowedNamespaces: []api.Name{"default"}, AllowedVIPCIDRs: []api.Name{p8bVIP + "/32"},
		AllowedExternalIPGroups: []string{"public"}, AllowedProtocols: []string{"TCP"}, AllowedModes: []string{"DNAT"},
		AllowedExternalPorts: []intstr.IntOrString{ext}, AllowedServicePorts: []intstr.IntOrString{target},
	}}
	svc := &core.Service{ObjectMeta: labObject("p8b"), Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer}}
	for i := range n {
		svc.Spec.Ports = append(svc.Spec.Ports, core.ServicePort{Name: fmt.Sprintf("tcp-%d", i), Port: int32(30000 + i), Protocol: core.ProtocolTCP})
	}
	app := &api.NATMapping{ObjectMeta: labObject("p8b"), Spec: api.NATMappingSpec{
		Gateway: "edge", ServiceRef: api.ServiceReference{Name: "p8b"},
		Mappings: []api.MappingGroup{{ServicePorts: &target, ExternalPorts: &ext, Protocols: []api.Protocol{"TCP"}}},
	}}
	return svc, app
}

func TestP8BObjects(t *testing.T) {
	for _, n := range []int{1, 8, 32, 100} {
		g := &api.NATGateway{Spec: api.NATGatewaySpec{Interface: "wan"}}
		g.Status.ExternalIPGroups = []api.GroupIdentity{{Name: "public", GroupID: "1"}}
		svc, app := p8bObjects(g, n)
		g.UID, svc.UID, app.UID = "g", "s", "a"
		svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: p8bVIP}}
		r := mapping.Request{Gateway: g, Service: svc, App: app, Policy: mapping.ParsePolicy(fixturePolicy("Independent"))}
		r.Resolve()
		if len(r.Choices) != n || r.OverLimit {
			t.Fatalf("size %d resolved %d slots: %s", n, len(r.Choices), r.Reason)
		}
		for i, c := range r.Choices {
			if len(c.Options) != 1 {
				t.Fatalf("size %d slot %d: %s", n, i, c.Reason)
			}
			m := c.Options[0].Mapping
			if !m.Valid() || m.Family != "IPv4" || m.Protocol != "TCP" || m.AddressType != "Static" || m.Mode != "DNAT" || m.ExternalAddress != wan || int(m.ExternalPort) != 20000+i || m.TargetAddress != p8bVIP || int(m.TargetPort) != 30000+i {
				t.Fatalf("size %d slot %d: unexpected mapping", n, i)
			}
		}
	}
}

// Require simultaneous current evidence for every distinct requested port.
func p8bReady(a *api.NATMapping, n int) bool {
	s := a.Status
	if s.ObservedGeneration != a.Generation || len(s.Mappings) != n || !meta.IsStatusConditionTrue(s.Conditions, "Ready") {
		return false
	}
	seen := make(map[int32]bool, n)
	for _, m := range s.Mappings {
		if seen[m.ExternalPort] || m.ExternalPort < 20000 || int(m.ExternalPort) >= 20000+n || m.TargetPort != 10000+m.ExternalPort ||
			m.ExternalAddress != wan || m.TargetAddress != p8bVIP || m.Protocol != "TCP" || m.Family != "IPv4" || m.Mode != "DNAT" ||
			m.Eligible != "True" || m.ConfigSynced != "True" || len(m.Endpoints) != 1 {
			return false
		}
		seen[m.ExternalPort] = true
		e := m.Endpoints[0]
		if e.Address != wan || e.Eligible != "True" || e.ConfigSynced != "True" || e.Applied != "True" || e.RuntimeVerified != "True" {
			return false
		}
	}
	return true
}

func (l *labFixture) p8bCheck(svc *core.Service, a *api.NATMapping) string {
	r := l.record(a)
	o, err := l.observe(l.ctx)
	must(l.T, err)
	if !started(a, r) || len(r.Entries) != len(a.Status.Mappings) || o.Revision == nil || !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != len(r.Entries) {
		l.Fatal("incomplete P8B evidence")
	}
	byID := make(map[string]gateway.Declaration, len(o.Mappings))
	for _, d := range o.Mappings {
		byID[d.Mapping.MappingID] = d
	}
	for _, m := range a.Status.Mappings {
		v, d := r.Entries[m.MappingID], byID[m.MappingID]
		if v == nil || v.Owner.ServiceUID != string(svc.UID) || v.Reservation != "Independent" || v.risky() || v.Version != m.MappingVersion ||
			d.Phase != "Active" || d.MappingVersion != m.MappingVersion || d.Mapping.AddressType != "Static" || d.Mapping.Interface != "wan" ||
			d.Mapping.ExternalAddress != wan || d.Mapping.TargetAddress != p8bVIP || d.Mapping.Protocol != "TCP" ||
			int32(d.Mapping.ExternalPort) != m.ExternalPort || int32(d.Mapping.TargetPort) != m.TargetPort || len(d.Endpoints) != 1 {
			l.Fatal("unexpected P8B declaration", m.ExternalPort)
		}
		e := d.Endpoints[0]
		if e.Address != wan || e.EndpointVersion != m.Endpoints[0].EndpointVersion || e.Commit.Result != "Succeeded" || e.Runtime.Result != "Match" {
			l.Fatal("unexpected P8B runtime", m.ExternalPort)
		}
	}
	return *o.Revision
}

// Each phase includes the initiating API operation or manager startup.
// Observation and traffic checks run separately from these measurements.
const p8bPhaseTimeout = 300 * time.Second

func (l *labFixture) p8bAwait(ctx context.Context, a *api.NATMapping, n int, before map[string]api.MappingResult) {
	uid, key := a.UID, client.ObjectKeyFromObject(a)
	must(l.T, wait.PollUntilContextCancel(ctx, 250*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		if err := l.k.Get(ctx, key, a); err != nil {
			return false, err
		}
		if a.UID != uid || a.DeletionTimestamp != nil {
			return false, fmt.Errorf("unexpected P8B application identity")
		}
		if !p8bReady(a, n) {
			return false, nil
		}
		if before != nil {
			for _, m := range a.Status.Mappings {
				old, ok := before[m.MappingID]
				if !ok || old.MappingVersion != m.MappingVersion || old.Endpoints[0].EndpointVersion != m.Endpoints[0].EndpointVersion {
					return false, fmt.Errorf("P8B restart changed port %d", m.ExternalPort)
				}
				prev, err := time.Parse(time.RFC3339Nano, old.Endpoints[0].LastCheckedAt)
				if err != nil {
					return false, err
				}
				now, err := time.Parse(time.RFC3339Nano, m.Endpoints[0].LastCheckedAt)
				if err != nil || !now.After(prev) {
					return false, err
				}
			}
		}
		return true, ctx.Err()
	}))
}

func (l *labFixture) p8bCreate(a *api.NATMapping, n int) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(l.ctx, p8bPhaseTimeout)
	defer cancel()
	must(l.T, l.k.Create(ctx, a))
	l.p8bAwait(ctx, a, n, nil)
	l.Logf("P8B size=%d converged_ms=%d", n, time.Since(start).Milliseconds())
}

// A Ready mapping can be followed immediately by a Secret-triggered probe.
// Stop only between rounds. Recheck after shutdown because polling cannot
// fence a concurrent begin. Never synthesize evidence for an unfinished round.
func (l *labFixture) p8bStop(stop func(), g *api.NATGateway, svc *core.Service, a *api.NATMapping, rev string) map[string]api.MappingResult {
	key, gatewayUID := client.ObjectKeyFromObject(g), g.UID
	idle := func() bool {
		must(l.T, l.k.Get(l.ctx, key, g))
		if g.UID != gatewayUID || g.DeletionTimestamp != nil {
			l.Fatal("unexpected P8B gateway identity")
		}
		return g.Status.PendingRound == "" && g.Status.Isolation == nil && meta.IsStatusConditionTrue(g.Status.Conditions, "Ready")
	}
	var last string
	l.wait("no stable gap between P8B management rounds", func() bool {
		if !idle() {
			last = ""
			return false
		}
		stable := last == g.ResourceVersion
		last = g.ResourceVersion
		return stable
	})
	stop()
	if !idle() {
		l.Fatal("P8B gateway not idle after shutdown; inspect pending round before restart")
	}
	uid, n := a.UID, len(a.Status.Mappings)
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(a), a))
	if a.UID != uid || !p8bReady(a, n) || l.p8bCheck(svc, a) != rev {
		l.Fatal("P8B inventory changed while stopping")
	}
	before := make(map[string]api.MappingResult, n)
	for _, m := range a.DeepCopy().Status.Mappings {
		before[m.MappingID] = m
	}
	return before
}

func (l *labFixture) p8bRestart(svc *core.Service, a *api.NATMapping, rev string, before map[string]api.MappingResult, startManager func() func()) func() {
	start := time.Now()
	ctx, cancel := context.WithTimeout(l.ctx, p8bPhaseTimeout)
	defer cancel()
	stop := startManager()
	l.p8bAwait(ctx, a, len(before), before)
	elapsed := time.Since(start)
	if l.p8bCheck(svc, a) != rev {
		l.Fatal("P8B restart changed revision")
	}
	l.Logf("P8B size=%d restarted_ms=%d", len(before), elapsed.Milliseconds())
	return stop
}

func (l *labFixture) p8bDelete(a *api.NATMapping, n int) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(l.ctx, p8bPhaseTimeout)
	defer cancel()
	secret := &core.Secret{ObjectMeta: labObject(prefix + string(a.UID))}
	must(l.T, l.k.Delete(ctx, a))
	for _, obj := range []client.Object{a, secret} {
		key := client.ObjectKeyFromObject(obj)
		must(l.T, wait.PollUntilContextCancel(ctx, 250*time.Millisecond, true, func(ctx context.Context) (bool, error) {
			err := l.k.Get(ctx, key, obj)
			if apierrors.IsNotFound(err) {
				return true, ctx.Err()
			}
			return false, err
		}))
	}
	l.Logf("P8B size=%d deleted_ms=%d", n, time.Since(start).Milliseconds())
}
