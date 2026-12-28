//go:build integration && m2 && linux && (m4a1 || (m4a2 && amd64))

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

type labCase struct {
	env, dir, plugin  string
	checkpointTimeout time.Duration
	serviceReady      func(*core.Service) bool
	wan6, vip6        string
}

func pairRead(t *testing.T, dir, name string) []byte {
	path := dir + name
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
	labCase
	wc      client.WithWatch
	app     *api.NATMapping
	svc     core.Service
	witness releaseWitness
}

// Only the independent WAN/PF observer may acknowledge a stage. Failure
// leaves the isolated VM in place for inspection, with no implicit re-open.
func (l *pairLab) checkpoint(stage string) {
	l.Log("waiting for WAN/PF", stage)
	must(l.T, os.WriteFile(l.dir+"stage", []byte(stage+"\n"), 0600))
	for end := time.Now().Add(l.checkpointTimeout); time.Now().Before(end); time.Sleep(time.Second) {
		if _, err := os.Lstat(l.dir + "continue"); os.IsNotExist(err) {
			continue
		}
		if strings.TrimSpace(string(pairRead(l.T, l.dir, "continue"))) != stage {
			l.Fatal("wrong checkpoint")
		}
		must(l.T, os.Remove(l.dir+"continue"))
		return
	}
	l.Fatal("independent verification timeout", stage)
}

func (l *pairLab) checkCluster() {
	var ns core.Namespace
	must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: "kube-system"}, &ns))
	if ns.UID == "" || string(ns.UID) != strings.TrimSpace(string(pairRead(l.T, l.dir, "cluster-uid"))) {
		l.Fatal("wrong API identity")
	}
	var nodes core.NodeList
	must(l.T, l.k.List(l.ctx, &nodes))
	if len(nodes.Items) != 1 || !slices.Contains(nodes.Items[0].Status.Addresses, core.NodeAddress{Type: core.NodeInternalIP, Address: "10.91.0.10"}) {
		l.Fatal("wrong K3s node")
	}
	must(l.T, l.k.Get(l.ctx, client.ObjectKey{Namespace: pairNS, Name: pairService}, &l.svc))
	if !l.serviceReady(&l.svc) {
		l.Fatal("unexpected isolated LoadBalancer Service")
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
	user, pass, ok := strings.Cut(string(pairRead(l.T, l.dir, "api")), ":")
	if !ok || strings.ContainsAny(user+pass, "\r\n") {
		l.Fatal("invalid lab credential file")
	}
	cfg := gateway.Config{Binding: b, CAPEM: pairRead(l.T, l.dir, "ca.crt"), ReadTimeout: 20 * time.Second}
	cred := gateway.Credentials{Binding: b, Type: string(core.SecretTypeBasicAuth), Username: user, Password: pass}
	dev, err := gateway.New(cfg, cred)
	must(l.T, err)
	l.device = dev
	l.Cleanup(dev.Close)
	return cfg, cred
}

func (l *pairLab) declaration(k dualKey, id string) gateway.Mapping {
	m := gateway.Mapping{MappingID: id, Interface: "wan", Family: k.family, Mode: "DNAT", Protocol: k.protocol, AddressType: "Static", ExternalAddress: wan, ExternalPort: pairPort, TargetAddress: pairVIP, TargetPort: pairPort}
	if k.family == "IPv6" {
		m.ExternalAddress, m.TargetAddress = l.wan6, l.vip6
	}
	return m
}

func (l *pairLab) preflight() {
	var req mapping.Request
	families := []string{"IPv4"}
	if l.vip6 != "" {
		families = append(families, "IPv6")
		// A newly qualified device can require Observe to populate the
		// runtime evidence behind Status. The subsequent probe must be Ready.
		_, err := l.device.Capabilities(l.ctx)
		must(l.T, err)
		o, err := l.observe(l.ctx)
		must(l.T, err)
		if o.Revision == nil || !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != 0 {
			l.Fatal("expected empty isolated gateway")
		}
	}
	for _, family := range families {
		for _, proto := range []string{"TCP", "UDP"} {
			m := l.declaration(dualKey{family, proto}, "probe-"+family+"-"+proto)
			req.Choices = append(req.Choices, mapping.Choice{Options: []mapping.Candidate{{Mapping: m}}})
		}
	}
	f := probe(l.ctx, l.device, []mapping.Request{req})
	cap := f.Capabilities
	n := uint64(len(req.Choices))
	if f.Reason != "" || cap.PluginVersion != l.plugin || cap.PlatformVersion != "26.7" || cap.Compatibility != "Full" ||
		!slices.Equal(cap.Permissions, []string{"Read", "Write"}) || len(cap.Profiles) != len(req.Choices) || cap.Limits.MaxMappings != n || cap.Limits.MaxEndpoints != n {
		l.Fatal("unqualified lab gateway", f.Reason, cap.Compatibility, f.Status.Health)
	}
	for _, c := range req.Choices {
		m := c.Options[0].Mapping
		if !f.Available[m.ExternalAddress] || f.Decisions[m.MappingID] != "Allow" {
			l.Fatal("missing isolated address or authorization", m.Family, m.Protocol)
		}
	}
	l.empty()
}

func (l *pairLab) gateway(cfg gateway.Config, cred gateway.Credentials) *api.NATGateway {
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

	if l.vip6 != "" {
		g.Spec.ExternalIPGroups = append(g.Spec.ExternalIPGroups, api.ExternalIPGroup{Name: "public6", Family: "IPv6", Addresses: []api.Name{api.Name(l.wan6)}})
		g.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{CIDRs: []api.Name{api.Name(l.vip6 + "/128")}, Mode: "DNAT"}}}
		p.AllowedVIPCIDRs = append(p.AllowedVIPCIDRs, api.Name(l.vip6+"/128"))
		p.AllowedExternalIPGroups = append(p.AllowedExternalIPGroups, "public6")
	}
	return g
}

func openPair(t *testing.T, target labCase) (*pairLab, *rest.Config) {
	if os.Getenv(target.env) == "" {
		t.Skip("requires a dedicated disposable lab")
	}
	dir, err := os.Lstat(strings.TrimSuffix(target.dir, "/"))
	must(t, err)
	cwd, err := os.Getwd()
	must(t, err)
	if os.Getenv(target.env) != "isolated" || !dir.IsDir() || dir.Mode().Perm() != 0700 || cwd != target.dir+"internal/controller" {
		t.Fatal("unexpected lab environment")
	}
	for _, name := range []string{"stage", "continue"} {
		if _, err := os.Lstat(target.dir + name); !os.IsNotExist(err) {
			t.Fatal("stale checkpoint")
		}
	}
	cfg := pairConfig(pairRead(t, target.dir, "kubeconfig"))
	if cfg == nil {
		t.Fatal("invalid lab config")
	}
	m, err := NewManager(cfg, "default", "0", nil)
	must(t, err)
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: m.GetScheme()})
	must(t, err)
	l := &pairLab{labM2: &labM2{T: t, ctx: t.Context(), k: c}, wc: c, labCase: target}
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

func (l *pairLab) prepare(cfg *rest.Config) (*api.NATGateway, func() func()) {
	t := l.T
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
	deviceCfg, cred := l.connect()
	l.preflight()
	manager := fixtureManagerConfig(t, cfg, true)
	checkPairAdmission(t, manager, l.k, &l.svc)
	g := l.gateway(deviceCfg, cred)
	seedSnapshot(t, l.k, true)
	return g, l.startPair(cfg, manager)
}

func (l *pairLab) applyPair(g *api.NATGateway, name string) {
	families, cidrs := "IPv4", pairVIP+"/32"
	if l.vip6 != "" {
		families += ", IPv6"
		cidrs += ", '" + l.vip6 + "/128'"
	}
	policy := "defaultFamilies: [" + families + "]\nvipReservation:\n  default: Cooperative\n  deployments:\n    - class: " + fixtureLBClass + "\n      allowedVIPCIDRs: [" + cidrs + "]\n      watchNamespaces: [" + pairNS + "]"
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": policy}})
	l.confirm(g)
	port := intstr.FromInt(pairPort)
	l.app = &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: pairNS, Name: name}, Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: pairService}, Mappings: []api.MappingGroup{{ServicePorts: &port}}}}
	l.create(l.app)
}

func (l *pairLab) outage(g *api.NATGateway, restart func(), first map[dualKey]pairEndpoint, pending dualKey, groups ...api.MappingGroup) {
	t, c := l.T, l.k
	ca := &core.ConfigMap{ObjectMeta: labObject(string(g.Spec.CARef))}
	must(t, c.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(t, c.Delete(l.ctx, ca, client.Preconditions{UID: &ca.UID, ResourceVersion: &ca.ResourceVersion}))
	l.offline()
	l.selectGroups(groups...)
	l.wait("UDP cleanup persisted", func() bool {
		r := l.record(endpointM2{app: l.app})
		v := r.Entries[first[pending].id]
		return v != nil && v.Cleaning && !v.Withdrawn
	})
	before := l.writerID()

	if before == "" {
		t.Fatal("missing first writer")
	}
	restart()
	l.wait("new writer", func() bool { current := l.writerID(); return current != "" && current != before })
	l.offline()
	l.checkOffline(first, pending)
	l.checkpoint("offline")
	l.checkOffline(first, pending)
	l.released(func() { l.create(&core.ConfigMap{ObjectMeta: labObject(ca.Name), Data: ca.Data}) }, first[pending])
}

func (l *pairLab) removePair(last ...pairEndpoint) {
	t, c := l.T, l.k
	l.released(func() { must(t, c.Delete(l.ctx, l.app, client.Preconditions{UID: &l.app.UID})) }, last...)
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

func (l *pairLab) selectGroups(groups ...api.MappingGroup) {
	l.wait("change selection", func() bool {
		var a api.NATMapping
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &a))
		if a.UID != l.app.UID || a.DeletionTimestamp != nil {
			l.Fatal("application replaced")
		}
		a.Spec.Mappings = groups
		err := l.k.Update(l.ctx, &a)
		if apierrors.IsConflict(err) {
			return false
		}
		must(l.T, err)
		return true
	})
}

// Both protocols may be withdrawn together. Start one watch before the
// change and collect both receipts even if the first Claim is already gone.
func (l *pairLab) released(change func(), targets ...pairEndpoint) {
	ctx, cancel := context.WithTimeout(l.ctx, 2*time.Minute)
	defer cancel()
	w, err := l.wc.Watch(ctx, &VIPReservationClaimList{})
	must(l.T, err)
	defer w.Stop()

	pending := make(map[string]pairEndpoint)
	for _, old := range targets {
		pending[old.claim.Name] = old
		l.witness.expect(old)
	}
	if len(pending) != len(targets) || len(targets) == 0 {
		l.Fatal("missing or duplicate release target")
	}
	change()
	for len(pending) > 0 {
		var ev watch.Event
		select {
		case <-l.witness.failed:
			l.Fatal("missing pre-release evidence")
		case <-ctx.Done():
			l.Fatal("missing Released receipt")
		case ev = <-w.ResultChan():
		}
		x, ok := ev.Object.(*VIPReservationClaim)
		if !ok || ev.Type == watch.Error {
			l.Fatal("Claim watch failed")
		}

		old, ok := pending[x.Name]
		if !ok {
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
			l.Log(x.Spec.VIP, x.Spec.Protocol, "withdrawn before Release at device revision", revision, "Released at generation", x.Generation, "resourceVersion", x.ResourceVersion)

			delete(pending, x.Name)
		}
	}
	for _, old := range targets {
		l.gone(&old.claim)
	}
}

func (l *pairLab) active(keys ...dualKey) map[dualKey]pairEndpoint {
	var app api.NATMapping
	l.wait("expected active endpoints", func() bool {
		app = api.NATMapping{}
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &app))
		if app.UID != l.app.UID {
			l.Fatal("application replaced")
		}
		if app.Status.ObservedGeneration != app.Generation || len(app.Status.Mappings) != len(keys) {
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
	if !started(&app, r) || len(r.Entries) != len(keys) {
		l.Fatal("journal count or binding")
	}
	result := map[dualKey]pairEndpoint{}
	for _, m := range app.Status.Mappings {
		v := r.Entries[m.MappingID]
		ep := m.Endpoints[0]
		k := dualKey{m.Family, m.Protocol}
		want := l.declaration(k, m.MappingID)
		if !slices.Contains(keys, k) || v == nil || v.Op == nil || v.Op.Pending || v.Op.Outcome != "Accepted" || v.risky() || v.Cleaning || v.Version != m.MappingVersion ||
			!gateway.ValidVersion(m.MappingVersion) || !gateway.ValidVersion(ep.EndpointVersion) || m.Mode != "DNAT" || m.TargetAddress != want.TargetAddress || m.TargetPort != pairPort || m.ExternalPort != pairPort || ep.Address != want.ExternalAddress || v.Owner.ServiceUID != string(l.svc.UID) {
			l.Fatal("unexpected accepted mapping", k)
		}
		journal := v.Mapping
		journal.Metadata = nil
		if journal != want {
			l.Fatal("journal mapping mismatch", k)
		}
		var x VIPReservationClaim
		must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: endpointName(v.Candidate)}, &x))
		if !v.matchesClaim(&x) || !claimConfirmed(&x, "Reserved") {
			l.Fatal("missing protection")
		}
		result[k] = pairEndpoint{id: m.MappingID, version: m.MappingVersion, endpoint: ep.EndpointVersion, applied: ep.LastAppliedAt, base: v.Base, claim: x, secret: client.ObjectKeyFromObject(r.secret), journalUID: r.UID}
	}
	if len(result) != len(keys) {
		l.Fatal("duplicate endpoint")
	}
	l.verifyDevice(result)
	return result
}

func (l *pairLab) unchanged(old, now pairEndpoint) {
	if old.journalUID != now.journalUID || old.claim.UID != now.claim.UID || !old.claim.Spec.equal(now.claim.Spec) || old.id != now.id || old.version != now.version || old.endpoint != now.endpoint || old.applied != now.applied || old.base != now.base {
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

func (l *pairLab) verifyDevice(pair map[dualKey]pairEndpoint) {
	o, err := l.observe(l.ctx)
	must(l.T, err)
	if !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != len(pair) || o.Revision == nil {
		l.Fatal("incomplete device evidence")
	}
	seen := map[dualKey]bool{}
	for _, d := range o.Mappings {
		key := dualKey{d.Mapping.Family, d.Mapping.Protocol}
		p, ok := pair[key]
		want := l.declaration(key, p.id)
		d.Mapping.Metadata = nil
		if !ok || seen[key] || d.Mapping != want || d.Phase != "Active" || d.BaseRevision != p.base || d.MappingVersion != p.version || len(d.Endpoints) != 1 || len(d.Deviations) != 0 {
			l.Fatal("wrong declaration")
		}
		seen[key] = true
		e := d.Endpoints[0]
		if e.Address != want.ExternalAddress || e.EndpointVersion != p.endpoint || e.Commit.Result != "Succeeded" || e.Commit.AppliedAt == nil || stamp(*e.Commit.AppliedAt) != p.applied ||
			e.Runtime.Result != "Match" || e.Runtime.CheckedAt == nil {
			l.Fatal("wrong endpoint")
		}
		l.Log(key.family, key.protocol, "protected, device revision", *o.Revision, "mapping", p.version, "endpoint", p.endpoint)
	}
}

func (l *pairLab) checkOffline(pair map[dualKey]pairEndpoint, pending dualKey) {
	r := l.record(endpointM2{app: l.app})
	if len(r.Entries) != len(pair) {
		l.Fatal("offline journal size")
	}
	for key, old := range pair {
		v := r.Entries[old.id]
		var x VIPReservationClaim
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(&old.claim), &x))
		if r.UID != old.journalUID || v == nil || v.Base != old.base || v.Withdrawn || v.Cleaning != (key == pending) || v.Version != old.version || x.UID != old.claim.UID ||
			!x.Spec.equal(old.claim.Spec) || !v.matchesClaim(&x) || !claimConfirmed(&x, "Reserved") {
			l.Fatal("offline protection lost", key)
		}
	}
	l.verifyDevice(pair)
}
