//go:build integration && m2 && m4a1 && linux

package controller

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	coord "k8s.io/api/coordination/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const pairDir = "/run/m4a1/"

func pairRead(t *testing.T, name string) []byte {
	path := pairDir + name
	s, err := os.Lstat(path)
	must(t, err)
	if !s.Mode().IsRegular() || s.Mode().Perm() != 0600 {
		t.Fatal("unsafe lab file", name)
	}
	data, err := os.ReadFile(path)
	must(t, err)
	return data
}

type pairLab struct {
	*labM2
	wc      client.WithWatch
	app     *api.NATMapping
	svc     core.Service
	witness releaseWitness
}

// Only the independent WAN/PF observer may acknowledge a stage. Failure
// leaves the isolated VM in place for inspection, with no implicit re-open.
func (l *pairLab) checkpoint(stage string) {
	l.Log("waiting for WAN/PF", stage)
	must(l.T, os.WriteFile(pairDir+"stage", []byte(stage+"\n"), 0600))
	for end := time.Now().Add(8 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if _, err := os.Lstat(pairDir + "continue"); os.IsNotExist(err) {
			continue
		}
		if strings.TrimSpace(string(pairRead(l.T, "continue"))) != stage {
			l.Fatal("wrong checkpoint")
		}
		must(l.T, os.Remove(pairDir+"continue"))
		return
	}
	l.Fatal("independent verification timeout", stage)
}

func (l *pairLab) checkCluster() {
	var ns core.Namespace
	must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: "kube-system"}, &ns))
	if ns.UID == "" || string(ns.UID) != strings.TrimSpace(string(pairRead(l.T, "cluster-uid"))) {
		l.Fatal("wrong API identity")
	}
	var nodes core.NodeList
	must(l.T, l.k.List(l.ctx, &nodes))
	if len(nodes.Items) != 1 || !slices.Contains(nodes.Items[0].Status.Addresses, core.NodeAddress{Type: core.NodeInternalIP, Address: "10.91.0.10"}) {
		l.Fatal("wrong K3s node")
	}
	must(l.T, l.k.Get(l.ctx, client.ObjectKey{Namespace: pairNS, Name: pairService}, &l.svc))
	if !pairServiceReady(&l.svc) {
		l.Fatal("not the isolated IPv4 Local pair")
	}
	ordinary := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"vip": pairVIP}}}
	ordinary.SetGroupVersionKind(claimGV.WithKind("VIPReservationClaim"))
	ordinary.SetName("ordinary")
	must(l.T, l.k.Create(l.ctx, ordinary.DeepCopy(), client.DryRunAll))
	ordinary.SetName("ext-nat-unauthorized")
	if !deniedByPolicy(l.k.Create(l.ctx, ordinary, client.DryRunAll)) {
		l.Fatal("consumer admission not enforced")
	}
}

func (l *pairLab) connect() (gateway.Config, gateway.Credentials) {
	b := gateway.Binding{Provider: "OPNsense", Host: "10.93.0.30", Port: 19443, TLSServerName: "opnsense.internal", CARef: "pair-ca"}
	user, pass, ok := strings.Cut(string(pairRead(l.T, "api")), ":")
	if !ok || strings.ContainsAny(user+pass, "\r\n") {
		l.Fatal("invalid lab credential file")
	}
	cfg := gateway.Config{Binding: b, CAPEM: pairRead(l.T, "ca.crt"), ReadTimeout: 20 * time.Second}
	cred := gateway.Credentials{Binding: b, Type: string(core.SecretTypeBasicAuth), Username: user, Password: pass}
	dev, err := gateway.New(cfg, cred)
	must(l.T, err)
	l.device = dev
	l.Cleanup(dev.Close)
	return cfg, cred
}

func (l *pairLab) preflight() {
	var req mapping.Request
	for _, proto := range []string{"TCP", "UDP"} {
		m := gateway.Mapping{MappingID: "probe-" + proto, Interface: "wan", Family: "IPv4", Mode: "DNAT", Protocol: proto, AddressType: "Static", ExternalAddress: wan, ExternalPort: pairPort, TargetAddress: pairVIP, TargetPort: pairPort}
		req.Choices = append(req.Choices, mapping.Choice{Options: []mapping.Candidate{{Mapping: m}}})
	}
	f := probe(l.ctx, l.device, []mapping.Request{req})
	cap := f.Capabilities
	if f.Reason != "" || cap.PluginVersion != "0.7.0" || cap.PlatformVersion != "26.7" || cap.Compatibility != "Full" ||
		!slices.Equal(cap.Permissions, []string{"Read", "Write"}) || len(cap.Profiles) != 2 || cap.Limits.MaxMappings != 2 || cap.Limits.MaxEndpoints != 2 ||
		!f.Available[wan] || f.Decisions["probe-TCP"] != "Allow" || f.Decisions["probe-UDP"] != "Allow" {
		l.Fatal("unqualified lab gateway", f.Reason, cap.Compatibility, f.Status.Health)
	}
	l.empty()
}

func (l *pairLab) gateway() *api.NATGateway {
	cfg, cred := l.connect()
	l.preflight()
	g := setupDevice(l.T, l.k, cfg, cred)
	g.Spec.TLSServerName = api.Name(cfg.TLSServerName)
	g.Spec.Timeouts = &api.Timeouts{Read: "20s", Write: "45s"}
	g.Spec.CheckInterval = "3s"
	g.Spec.ExternalIPGroups[0].Addresses = []api.Name{wan}
	p := &g.Spec.Policies[0]
	p.AllowedNamespaces = []api.Name{pairNS}
	p.AllowedVIPCIDRs = []api.Name{pairVIP + "/32"}
	p.AllowedProtocols = []string{"TCP", "UDP"}
	p.AllowedExternalPorts = []intstr.IntOrString{intstr.FromInt(pairPort)}
	p.AllowedServicePorts = p.AllowedExternalPorts
	return g
}

func openPair(t *testing.T) (*pairLab, *rest.Config) {
	if os.Getenv("ENAT_M4A1") == "" {
		t.Skip("requires the disposable M4A.1 lab")
	}
	dir, err := os.Lstat(strings.TrimSuffix(pairDir, "/"))
	must(t, err)
	cwd, err := os.Getwd()
	must(t, err)
	if os.Getenv("ENAT_M4A1") != "isolated" || !dir.IsDir() || dir.Mode().Perm() != 0700 || cwd != pairDir+"internal/controller" {
		t.Fatal("unexpected lab environment")
	}
	for _, name := range []string{"stage", "continue"} {
		if _, err := os.Lstat(pairDir + name); !os.IsNotExist(err) {
			t.Fatal("stale checkpoint")
		}
	}
	cfg := pairConfig(pairRead(t, "kubeconfig"))
	if cfg == nil {
		t.Fatal("invalid lab config")
	}
	m, err := NewManager(cfg, "default", "0", nil)
	must(t, err)
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: m.GetScheme()})
	must(t, err)
	l := &pairLab{labM2: &labM2{T: t, ctx: t.Context(), k: c}, wc: c}
	l.checkCluster()
	return l, cfg
}

func (l *pairLab) startPair(cfg, controllerCfg *rest.Config) func() func() {
	l.witness.reader, l.witness.observe, l.witness.failed = l.k, l.observe, make(chan struct{})
	controllerCfg.Wrap(l.witness.wrap)
	return func() func() {
		return startLabManager(l.T, cfg, controllerCfg, Options{Namespace: "default", Controller: fixtureController, ClaimAccess: true, writeGateway: "edge"})
	}
}

func TestM4A1(t *testing.T) {
	l, cfg := openPair(t)
	var claims VIPReservationClaimList
	var gws api.NATGatewayList
	var a api.NATMappingList
	var actions api.NATGatewayActionList
	for _, list := range []client.ObjectList{&claims, &gws, &a, &actions} {
		must(t, l.k.List(l.ctx, list))
	}
	if len(claims.Items)+len(gws.Items)+len(a.Items)+len(actions.Items) > 0 {
		t.Fatal("nonempty control plane")
	}
	g := l.gateway()
	seedSnapshot(t, l.k, true)
	start := l.startPair(cfg, fixtureManagerConfig(t, cfg, true))
	stop := start()
	defer stop()
	policy := "defaultFamilies: [IPv4]\nvipReservation:\n  default: Cooperative\n  deployments:\n    - class: " + fixtureLBClass + "\n      allowedVIPCIDRs: [" + pairVIP + "/32]\n      watchNamespaces: [" + pairNS + "]"
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": policy}})
	l.confirm(g)
	l.runPair(g, start, stop)
}

func (l *pairLab) runPair(g *api.NATGateway, start func() func(), stop func()) {
	t, c := l.T, l.k
	port := intstr.FromInt(pairPort)
	l.app = &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: pairNS, Name: "m4a1"}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: pairService}, Mappings: []api.MappingGroup{{ServicePorts: &port}}}}
	l.create(l.app)
	first := l.active("TCP", "UDP")
	l.checkpoint("pair")
	ca := &core.ConfigMap{ObjectMeta: labObject(string(g.Spec.CARef))}
	must(t, c.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(t, c.Delete(l.ctx, ca, client.Preconditions{UID: &ca.UID, ResourceVersion: &ca.ResourceVersion}))
	l.offline()
	l.selectProtocols("TCP")
	l.wait("UDP cleanup persisted", func() bool {
		r := l.record(endpointM2{app: l.app})
		v := r.Entries[first["UDP"].id]
		return v != nil && v.Cleaning && !v.Withdrawn
	})
	before := l.writerID()
	stop()
	stop = start()
	defer stop()
	l.wait("new writer", func() bool { current := l.writerID(); return current != "" && current != before })
	l.offline()
	l.checkOffline(first)
	l.checkpoint("offline")
	l.checkOffline(first)
	l.released(first["UDP"], func() { l.create(&core.ConfigMap{ObjectMeta: labObject(ca.Name), Data: ca.Data}) })
	l.unchanged(first["TCP"], l.active("TCP")["TCP"])
	l.checkpoint("tcp")
	l.selectProtocols("TCP", "UDP")
	pair := l.active("TCP", "UDP")
	l.unchanged(first["TCP"], pair["TCP"])
	if !first["UDP"].recreated(pair["UDP"]) {
		l.Fatal("UDP re-creation identity")
	}
	l.checkpoint("restored")
	l.released(pair["TCP"], func() { l.selectProtocols("UDP") })
	l.unchanged(pair["UDP"], l.active("UDP")["UDP"])
	l.checkpoint("udp")
	l.removePair(pair["UDP"])
	l.checkpoint("empty")
}

func (l *pairLab) removePair(last pairEndpoint) {
	t, c := l.T, l.k
	l.released(last, func() { must(t, c.Delete(l.ctx, l.app, client.Preconditions{UID: &l.app.UID})) })
	l.gone(l.app)
	l.gone(&core.Secret{ObjectMeta: labObject(prefix + string(l.app.UID))})
	var claims VIPReservationClaimList
	must(t, c.List(l.ctx, &claims))
	if len(claims.Items) != 0 {
		t.Fatal("residual claim")
	}
	l.empty()
}

func (l *pairLab) writerID() string {
	var lease coord.Lease
	err := l.k.Get(l.ctx, client.ObjectKey{Namespace: "default", Name: "external-nat-writer"}, &lease)
	if apierrors.IsNotFound(err) {
		return ""
	}
	must(l.T, err)
	if lease.Spec.HolderIdentity == nil {
		return ""
	}
	return *lease.Spec.HolderIdentity
}

func (l *pairLab) offline() {
	l.wait("CA outage", func() bool {
		var g api.NATGateway
		must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: "edge"}, &g))
		return g.Status.Reason == "ConnectionInvalid" && g.Status.PendingRound == ""
	})
}

func (l *pairLab) selectProtocols(protocols ...api.Protocol) {
	l.wait("change protocol selection", func() bool {
		var a api.NATMapping
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &a))
		if a.UID != l.app.UID || a.DeletionTimestamp != nil {
			l.Fatal("application replaced")
		}
		a.Spec.Mappings[0].Protocols = protocols
		err := l.k.Update(l.ctx, &a)
		if apierrors.IsConflict(err) {
			return false
		}
		must(l.T, err)
		return true
	})
}

func (l *pairLab) released(old pairEndpoint, change func()) {
	ctx, cancel := context.WithTimeout(l.ctx, 2*time.Minute)
	defer cancel()
	w, err := l.wc.Watch(ctx, &VIPReservationClaimList{})
	must(l.T, err)
	defer w.Stop()
	l.witness.expect(old)
	change()
	for {
		var ev watch.Event
		select {
		case <-l.witness.failed:
			l.Fatal("missing pre-release evidence", old.claim.Spec.Protocol)
		case <-ctx.Done():
			l.Fatal("missing Released receipt")
		case ev = <-w.ResultChan():
		}
		x, ok := ev.Object.(*VIPReservationClaim)
		if !ok || ev.Type == watch.Error {
			l.Fatal("Claim watch failed")
		}
		if x.Name != old.claim.Name {
			continue
		}
		if x.UID != old.claim.UID || ev.Type == watch.Deleted {
			l.Fatal("lost claim before Released receipt")
		}
		if claimConfirmed(x, "Released") {
			expected := old.claim.Spec
			expected.Intent, expected.RequestID = "Release", x.Spec.RequestID
			if !expected.equal(x.Spec) || x.Spec.RequestID == old.claim.Spec.RequestID || x.Generation <= old.claim.Generation {
				l.Fatal("invalid release")
			}
			revision := l.witness.proof(x)
			if revision == "" {
				l.Fatal("no independent proof before Release")
			}
			l.Log(x.Spec.Protocol, "withdrawn before Release at device revision", revision, "Released at generation", x.Generation, "resourceVersion", x.ResourceVersion)
			l.gone(x)
			return
		}
	}
}

func (l *pairLab) active(protocols ...string) map[string]pairEndpoint {
	var app api.NATMapping
	l.wait("active "+strings.Join(protocols, "+"), func() bool {
		app = api.NATMapping{}
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &app))
		if app.UID != l.app.UID {
			l.Fatal("application replaced")
		}
		if app.Status.ObservedGeneration != app.Generation || len(app.Status.Mappings) != len(protocols) {
			return false
		}
		for _, m := range app.Status.Mappings {
			if len(m.Endpoints) != 1 {
				return false
			}
			ep := m.Endpoints[0]
			if ep.RuntimeVerified != "True" || ep.Eligible != "True" || ep.ConfigSynced != "True" || ep.Applied != "True" {
				return false
			}
		}
		return true
	})
	r := l.record(endpointM2{app: &app})
	if !started(&app, r) || len(r.Entries) != len(protocols) {
		l.Fatal("journal count or binding")
	}
	result := map[string]pairEndpoint{}
	for _, m := range app.Status.Mappings {
		v := r.Entries[m.MappingID]
		ep := m.Endpoints[0]
		if !slices.Contains(protocols, m.Protocol) || v == nil || v.Mapping.Protocol != m.Protocol || v.Op == nil || v.Op.Pending || v.Op.Outcome != "Accepted" || v.risky() || v.Cleaning || v.Version != m.MappingVersion ||
			m.TargetAddress != pairVIP || m.TargetPort != pairPort || m.ExternalPort != pairPort || ep.Address != wan || v.Owner.ServiceUID != string(l.svc.UID) {
			l.Fatal("unexpected accepted mapping")
		}
		var x VIPReservationClaim
		must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: endpointName(v.Candidate)}, &x))
		if !v.matchesClaim(&x) || !claimConfirmed(&x, "Reserved") {
			l.Fatal("missing protection")
		}
		result[m.Protocol] = pairEndpoint{id: m.MappingID, version: m.MappingVersion, endpoint: ep.EndpointVersion, applied: ep.LastAppliedAt, base: v.Base, claim: x, secret: client.ObjectKeyFromObject(r.secret), journalUID: r.UID}
	}
	if len(result) != len(protocols) {
		l.Fatal("duplicate protocol")
	}
	l.verifyDevice(result)
	return result
}

func (l *pairLab) unchanged(old, now pairEndpoint) {
	if old.claim.UID != now.claim.UID || !old.claim.Spec.equal(now.claim.Spec) || old.id != now.id || old.version != now.version || old.endpoint != now.endpoint || old.applied != now.applied || old.base != now.base {
		l.Fatal("surviving protocol changed")
	}
}

// Independent reads can contend with the writer on the device. Never
// retry a mutation, a partial observation or an unexpected error.
func (l *pairLab) observe(ctx context.Context) (gateway.Observation, error) {
	for i := 0; ; i++ {
		o, err := l.device.Observe(ctx)
		h, ok := err.(*gateway.HTTPError)
		if !ok || h.Status != 503 || h.Code != "EvidenceIncomplete" || i >= 3 {
			return o, err
		}
		delay := max(time.Second<<i, time.Until(h.Retry.All))
		if delay > 10*time.Second {
			return o, err
		}
		l.Log("independent Observe 503 EvidenceIncomplete, retry after", delay)
		select {
		case <-ctx.Done():
			return gateway.Observation{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (l *pairLab) verifyDevice(pair map[string]pairEndpoint) {
	o, err := l.observe(l.ctx)
	must(l.T, err)
	if !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != len(pair) || o.Revision == nil {
		l.Fatal("incomplete device evidence")
	}
	seen := map[string]bool{}
	for _, d := range o.Mappings {
		proto := d.Mapping.Protocol
		p, ok := pair[proto]
		want := gateway.Mapping{MappingID: p.id, Family: "IPv4", Mode: "DNAT", Interface: "wan", AddressType: "Static", Protocol: proto, ExternalAddress: wan, ExternalPort: pairPort, TargetAddress: pairVIP, TargetPort: pairPort}
		d.Mapping.Metadata = nil
		if !ok || seen[proto] || d.Mapping != want || d.Phase != "Active" || d.BaseRevision != p.base || d.MappingVersion != p.version || len(d.Endpoints) != 1 || len(d.Deviations) != 0 {
			l.Fatal("wrong declaration")
		}
		seen[proto] = true
		e := d.Endpoints[0]
		if e.Address != wan || e.EndpointVersion != p.endpoint || e.Commit.Result != "Succeeded" || e.Commit.AppliedAt == nil || stamp(*e.Commit.AppliedAt) != p.applied ||
			e.Runtime.Result != "Match" || e.Runtime.CheckedAt == nil {
			l.Fatal("wrong endpoint")
		}
		l.Log(proto, "protected, device revision", *o.Revision, "mapping", p.version, "endpoint", p.endpoint)
	}
}

func (l *pairLab) checkOffline(pair map[string]pairEndpoint) {
	r := l.record(endpointM2{app: l.app})
	for proto, old := range pair {
		v := r.Entries[old.id]
		var x VIPReservationClaim
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(&old.claim), &x))
		if v == nil || v.Withdrawn || v.Cleaning != (proto == "UDP") || v.Version != old.version || x.UID != old.claim.UID ||
			!x.Spec.equal(old.claim.Spec) || !v.matchesClaim(&x) || !claimConfirmed(&x, "Reserved") {
			l.Fatal("offline protection lost", proto)
		}
	}
	l.verifyDevice(pair)
}
