//go:build integration && m2 && m4a2 && m4a4 && linux && amd64

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const secondWAN = "10.40.0.3"

// Use a separate API reader and a separate device observer before the
// manager sends the new Reserve request. Never forward an unproved change.
type renewalWitness struct {
	mu                sync.Mutex
	l                 *pairLab
	old               pairEndpoint
	members           map[string]pairEndpoint
	siblings          map[string]pairEndpoint
	request, revision string
}

type renewalTransport struct {
	http.RoundTripper
	w *renewalWitness
}

func (tr renewalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/apis/"+claimGV.String()+"/vipreservationclaims/") && !tr.w.verify(req) {
		if req.Body != nil {
			req.Body.Close()
		}
		// A later successful retry must not hide an earlier unverified PUT.
		tr.w.l.Errorf("Claim update blocked by renewal witness")
		return nil, errors.New("unproved shared Claim renewal")
	}
	return tr.RoundTripper.RoundTrip(req)
}

func (w *renewalWitness) verify(req *http.Request) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	old := w.old
	if old.id == "" {
		return true
	}
	if req.GetBody == nil {
		return false
	}
	body, err := req.GetBody()
	if err != nil {
		return false
	}
	defer body.Close()
	var next, prev VIPReservationClaim
	if json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&next) != nil {
		return false
	}
	for _, peer := range w.siblings {
		if next.UID == peer.claim.UID {
			return next.Name == peer.claim.Name && next.Spec.Equal(peer.claim.Spec)
		}
	}
	if next.UID != old.claim.UID || next.Name != old.claim.Name {
		return false
	}
	if next.Spec.Intent == "Release" {
		return w.request != "" // releaseWitness checks the final withdrawal
	}
	expected := old.claim.Spec
	expected.RequestID = next.Spec.RequestID
	if !expected.Equal(next.Spec) || expected.RequestID == "" {
		return false
	}
	if expected.RequestID == old.claim.Spec.RequestID {
		return w.request == ""
	}
	if w.request != "" && w.request != expected.RequestID {
		return false
	}
	ctx, cancel := context.WithTimeout(req.Context(), 15*time.Second)
	defer cancel()
	if w.l.k.Get(ctx, client.ObjectKeyFromObject(&next), &prev) != nil || prev.UID != next.UID || prev.ResourceVersion != next.ResourceVersion {
		return false
	}
	if prev.Spec.Equal(next.Spec) {
		return w.request == expected.RequestID
	}
	var s core.Secret
	if !prev.Spec.Equal(old.claim.Spec) || !claimConfirmed(&prev, "Invalidated") ||
		w.l.k.Get(ctx, old.secret, &s) != nil || string(s.UID) != old.journalUID {
		return false
	}
	r, err := decode(&s)
	if err != nil || len(r.Entries) != 1+len(w.siblings) {
		return false
	}
	o, err := w.l.observe(ctx)
	if err != nil || o.Revision == nil || !gateway.ValidVersion(*o.Revision) || !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != len(w.siblings) {
		return false
	}
	for id, peer := range w.siblings {
		v := r.Entries[id]
		if v == nil || v.Version != peer.version || v.Base != peer.base || !v.matchesClaim(&peer.claim) || v.Cleaning ||
			!slices.ContainsFunc(o.Mappings, func(d gateway.Declaration) bool {
				return d.Mapping.MappingID == id && d.MappingVersion == peer.version && len(d.Endpoints) == 1 && d.Endpoints[0].EndpointVersion == peer.endpoint
			}) {
			return false
		}
	}
	for _, member := range w.members {
		if gateway.Compare(*o.Revision, member.version) <= 0 || gateway.Compare(*o.Revision, member.endpoint) <= 0 {
			return false
		}
	}
	for id, v := range r.Entries {
		if _, sibling := w.siblings[id]; sibling {
			continue
		}
		member, ok := w.members[id]
		if !ok || member.version != v.Version || member.base != v.Base || !v.matchesClaim(&prev) ||
			!v.readyForRenewal() || v.RenewID != expected.RequestID || v.Op == nil || v.Op.Kind != "Delete" ||
			!mapping.Withdrawn(v.Mapping, v.Op.Expected, o, true) {
			return false
		}
	}
	w.request, w.revision = expected.RequestID, *o.Revision
	return true
}

func multipleService(s *core.Service) bool {
	return s.Namespace == pairNS && s.Name == pairService && s.UID != "" && s.DeletionTimestamp == nil &&
		s.Spec.Type == core.ServiceTypeLoadBalancer && s.Spec.LoadBalancerClass != nil && *s.Spec.LoadBalancerClass == fixtureLBClass &&
		s.Spec.ExternalTrafficPolicy == core.ServiceExternalTrafficPolicyLocal && len(s.Spec.Ports) == 1 &&
		s.Spec.Ports[0].Protocol == "TCP" && s.Spec.Ports[0].Port == pairPort && len(s.Status.LoadBalancer.Ingress) == 1 &&
		s.Status.LoadBalancer.Ingress[0].IP == pairVIP && !slices.ContainsFunc(s.Status.LoadBalancer.Ingress[0].Ports, func(p core.PortStatus) bool { return p.Error != nil && *p.Error != "" })
}

func (l *pairLab) multiplePreflight() {
	_, err := l.device.Capabilities(l.ctx)
	must(l.T, err)
	_, err = l.observe(l.ctx)
	must(l.T, err)
	l.empty()
	var q mapping.Request
	for _, ip := range []string{wan, secondWAN} {
		for n := range 2 {
			m := l.declaration(dualKey{"IPv4", "TCP"}, "probe-"+ip+"-"+string(rune('a'+n)), false)
			m.ExternalAddress, m.ExternalPort = ip, pairPort+uint16(n)
			q.Choices = append(q.Choices, mapping.Choice{Options: []mapping.Candidate{{Mapping: m}}})
		}
	}
	f := probe(l.ctx, l.device, []mapping.Request{q})
	c := f.Capabilities
	if f.Reason != "" || c.PluginVersion != l.plugin || c.PlatformVersion != "26.7" || c.Compatibility != "Full" ||
		!slices.Equal(c.Permissions, []string{"Read", "Write"}) || c.Limits.MaxMappings != 3 || c.Limits.MaxEndpoints != 2 || len(c.Profiles) != 1 {
		l.Fatal("unexpected shared device", f.Reason, c.Compatibility, f.Status.Health)
	}
	p := c.Profiles[0]
	if p.Family != "IPv4" || p.Mode != "DNAT" || p.Protocol != "TCP" || p.AddressType != "Static" || !slices.Equal(p.MultipleExternalEntries, []string{"Combined"}) {
		l.Fatal("wrong sharing profile")
	}
	for _, ch := range q.Choices {
		m := ch.Options[0].Mapping
		if f.CheckBlock(m) != "" || f.Decisions[m.MappingID] != "Allow" {
			l.Fatal("entry not authorized")
		}
	}
}

type sharedView struct {
	active   map[string]pairEndpoint
	waiting  api.MappingResult
	rejected api.Decision
}

func (l *pairLab) sharedStatus(n int, partial bool) sharedView {
	var a api.NATMapping
	var x VIPReservationClaim
	want := n
	if partial {
		want++
	}
	l.wait("shared status", func() bool {
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &a))
		if l.app.UID != a.UID {
			l.Fatal("replaced application")
		}
		s := a.Status.Summary
		if s == nil || a.Status.ObservedGeneration != a.Generation || s.Confirmed != int64(n) || s.Attempted != s.Confirmed ||
			len(a.Status.Mappings) != want || partial && (s.State != "PartialSuccess" || s.Waiting != 1 || len(a.Status.Decisions) != 4) ||
			!partial && (s.State != "Ready" || s.Waiting != 0 || len(a.Status.Decisions) != n) {
			return false
		}
		var claims VIPReservationClaimList
		must(l.T, l.k.List(l.ctx, &claims))
		if len(claims.Items) != 1 || !claimConfirmed(&claims.Items[0], "Reserved") {
			return false
		}
		x = claims.Items[0]
		for _, d := range a.Status.Decisions {
			if d.ClaimName != x.Name || d.ClaimState != "Reserved" {
				return false
			}
		}
		r := l.record(&a)
		return started(&a, r) && len(r.Entries) == len(a.Status.Decisions)
	})
	var svc core.Service
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(&l.svc), &svc))
	if svc.UID != l.svc.UID || !multipleService(&svc) || x.Spec.ServiceRef == nil || x.Spec.ServiceRef.UID != string(svc.UID) ||
		x.Spec.VIP != pairVIP || x.Spec.ServicePort != pairPort || x.Spec.Protocol != "TCP" || x.Spec.Intent != "Reserve" {
		l.Fatal("wrong Service or Claim")
	}
	r := l.record(&a)
	o, err := l.observe(l.ctx)
	must(l.T, err)
	if o.Revision == nil || !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != want {
		l.Fatal("incomplete device view")
	}
	s := sharedView{active: map[string]pairEndpoint{}}
	seen := map[string]bool{}
	var letters []string
	for _, d := range a.Status.Decisions {
		v := r.Entries[d.MappingID]
		if v == nil || !v.matchesClaim(&x) || v.Cleaning || v.risky() || v.Op != nil && v.Op.Pending || v.Owner.ServiceUID != string(svc.UID) {
			l.Fatal("unprotected entry")
		}
		m := v.Mapping
		m.Metadata = nil
		desired := l.declaration(dualKey{"IPv4", "TCP"}, d.MappingID, false)
		desired.ExternalAddress, desired.ExternalPort = d.ExternalAddress, uint16(d.ExternalPort)
		if m != desired || d.ExternalAddress != wan && d.ExternalAddress != secondWAN || d.ExternalPort < pairPort || d.ExternalPort > pairPort+1 {
			l.Fatal("unexpected exposure")
		}
		letter := int(d.ExternalPort) - pairPort
		if d.ExternalAddress == secondWAN {
			letter += 2
		}
		cell := string("ABCD"[letter])
		if seen[cell] {
			l.Fatal("duplicate exposure")
		}
		seen[cell] = true
		if v.Version == "" {
			if !partial || d.Eligible != "False" || d.Reason != "CapacityExceeded" || v.Rejection != d.Reason {
				l.Fatal("missing explicit rejection")
			}
			s.rejected = d
			continue
		}
		i := slices.IndexFunc(a.Status.Mappings, func(row api.MappingResult) bool { return row.MappingID == d.MappingID })
		j := slices.IndexFunc(o.Mappings, func(row gateway.Declaration) bool { return row.Mapping.MappingID == d.MappingID })
		if i < 0 || j < 0 {
			l.Fatal("missing logical entry")
		}
		status, dev := a.Status.Mappings[i], o.Mappings[j]
		dev.Mapping.Metadata = nil
		if dev.Mapping != m || status.MappingVersion != v.Version || dev.MappingVersion != v.Version || status.ConfigSynced != "True" ||
			dev.BaseRevision != v.Base || dev.Phase != "Active" || len(dev.Deviations) > 0 || status.ExternalAddress != m.ExternalAddress || status.ExternalPort != int32(m.ExternalPort) {
			l.Fatal("device, status and journal differ")
		}
		if len(status.Waiting) > 0 {
			if !partial || !slices.Equal(status.Waiting, []api.WaitingEntry{{Address: m.ExternalAddress, Reason: "CapacityExceeded"}}) ||
				len(dev.Waiting) != 1 || dev.Waiting[0].Reason != "CapacityExceeded" || len(dev.Endpoints) != 0 || len(status.Endpoints) != 0 {
				l.Fatal("bad waiting evidence")
			}
			s.waiting = status
			continue
		}
		if len(status.Endpoints) != 1 || len(dev.Endpoints) != 1 {
			l.Fatal("wrong endpoint count")
		}
		ep, e := status.Endpoints[0], dev.Endpoints[0]
		if ep.Eligible != "True" || ep.RuntimeVerified != "True" || ep.Applied != "True" || ep.ConfigSynced != "True" ||
			e.EndpointVersion != ep.EndpointVersion || e.Runtime.Result != "Match" || e.Commit.Result != "Succeeded" ||
			e.Commit.AppliedAt == nil || stamp(*e.Commit.AppliedAt) != ep.LastAppliedAt || ep.Address != m.ExternalAddress {
			l.Fatal("endpoint mismatch")
		}
		letters = append(letters, cell)
		s.active[d.MappingID] = pairEndpoint{id: d.MappingID, version: v.Version, base: v.Base, endpoint: ep.EndpointVersion, applied: ep.LastAppliedAt,
			claim: x, journalUID: r.UID, secret: client.ObjectKeyFromObject(r.secret)}
	}
	if len(s.active) != n || partial && (s.rejected.MappingID == "" || s.waiting.MappingID == "") {
		l.Fatal("incomplete allocation")
	}
	slices.Sort(letters)
	l.Log("live", strings.Join(letters, ""), "state", a.Status.Summary.State, "logical", want, "revision", *o.Revision, "Claim generation", x.Generation)
	return s
}

// Keep the waiting member and drop the rejected one, independent of the
// mapping IDs generated from this run's Service and application UIDs.
func (l *pairLab) shrinkShared(g *api.NATGateway, waiting api.MappingResult, byPort bool) {
	if byPort {
		service, external := intstr.FromInt(pairPort), intstr.FromInt(int(waiting.ExternalPort))
		l.selectGroups(api.MappingGroup{ServicePorts: &service, ExternalPorts: &external})
		return
	}
	l.wait("shrink public group", func() bool {
		var current api.NATGateway
		must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(g), &current))
		if current.UID != g.UID || current.DeletionTimestamp != nil || len(current.Spec.ExternalIPGroups) != 1 ||
			!slices.Equal(current.Spec.ExternalIPGroups[0].Addresses, []api.Name{wan, secondWAN}) {
			l.Fatal("gateway changed")
		}
		current.Spec.ExternalIPGroups[0].Addresses = []api.Name{api.Name(waiting.ExternalAddress)}
		err := l.k.Update(l.ctx, &current)
		if apierrors.IsConflict(err) {
			return false
		}
		must(l.T, err)
		return true
	})
}

// Build for the disposable m6k3s VM only. Never write receipts or the
// Service status. The real LB must confirm every change to the Claim.
func TestM4A4(t *testing.T) {
	l, cfg := openPair(t, labCase{env: "ENAT_M4A4", dir: "/run/m4a2/", plugin: "0.10.0", checkpointTimeout: 10 * time.Minute, serviceReady: multipleService})
	var claims VIPReservationClaimList
	var gateways api.NATGatewayList
	var apps api.NATMappingList
	var actions api.NATGatewayActionList
	for _, list := range []client.ObjectList{&claims, &gateways, &apps, &actions} {
		must(t, l.k.List(l.ctx, list))
	}
	if len(claims.Items)+len(gateways.Items)+len(apps.Items)+len(actions.Items) != 0 {
		t.Fatal("nonempty control plane")
	}
	dev, cred := l.connect()
	l.multiplePreflight()
	manager := fixtureManagerConfig(t, cfg, true)
	checkPairAdmission(t, manager, l.k, &l.svc)
	g := l.gateway(dev, cred)
	g.Spec.ExternalIPGroups[0].Addresses = []api.Name{wan, secondWAN}
	g.Spec.Policies[0].AllowedProtocols = []string{"TCP"}
	g.Spec.Policies[0].AllowedExternalPorts = []intstr.IntOrString{intstr.FromString("56301-56302")}
	seedSnapshot(t, l.k, true)
	w := &renewalWitness{l: l}
	manager.Wrap(func(rt http.RoundTripper) http.RoundTripper { return renewalTransport{rt, w} })
	stop := l.startPair(cfg, manager)()
	defer stop()
	policy := "defaultFamilies: [IPv4]\nvipReservation:\n  default: Cooperative\n  deployments:\n    - class: " + fixtureLBClass + "\n      allowedVIPCIDRs: [" + pairVIP + "/32]\n      watchNamespaces: [" + pairNS + "]"
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": policy}})
	l.confirm(g)
	l.checkpoint("before")

	ports, external := intstr.FromString("56301,56301"), intstr.FromString("56301-56302")
	l.app = &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: pairNS, Name: "m4a4"}, Spec: api.NATMappingSpec{
		Gateway: "edge", ServiceRef: api.ServiceReference{Name: pairService}, Mappings: []api.MappingGroup{{ServicePorts: &ports, ExternalPorts: &external}}}}
	l.create(l.app)
	first := l.sharedStatus(2, true)
	l.checkpoint("partial")
	byPort := first.waiting.ExternalPort != first.rejected.ExternalPort
	l.shrinkShared(g, first.waiting, byPort)
	pair := l.sharedStatus(2, false)
	id := first.waiting.MappingID
	promoted, ok := pair.active[id]
	if !ok || promoted.version != first.waiting.MappingVersion || promoted.endpoint == "" {
		t.Fatal("waiting declaration was replaced")
	}
	for key, ep := range pair.active {
		if key != id {
			l.unchanged(first.active[key], ep)
			if ep.claim.UID != promoted.claim.UID {
				t.Fatal("split protection")
			}
		}
	}
	l.checkpoint("promoted")
	// The observer still has its own verified CA. Remove only the temporary
	// controller's trust ConfigMap, never the real LB's connection.
	ca := &core.ConfigMap{ObjectMeta: labObject(string(g.Spec.CARef))}
	must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(t, l.k.Delete(l.ctx, ca, client.Preconditions{UID: &ca.UID, ResourceVersion: &ca.ResourceVersion}))
	l.offline()
	w.mu.Lock()
	w.old, w.members = promoted, pair.active
	w.mu.Unlock()
	l.checkpoint("invalidate")
	l.wait("real LB Invalidated, both old entries held", func() bool {
		var x VIPReservationClaim
		must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(&promoted.claim), &x))
		if x.UID != promoted.claim.UID || !x.Spec.Equal(promoted.claim.Spec) {
			t.Fatal("premature turnover")
		}
		if !claimConfirmed(&x, "Invalidated") {
			return false
		}
		r := l.record(l.app)
		if r.UID != promoted.journalUID || len(r.Entries) != len(pair.active) {
			t.Fatal("journal replaced or shrunk while offline")
		}
		for key, ep := range pair.active {
			v := r.Entries[key]
			if v == nil || v.Version != ep.version || v.Base != ep.base || !v.matchesClaim(&x) || v.Withdrawn || v.RenewID != "" {
				t.Fatal("lost protected responsibility")
			}
			if !v.Invalidated || !v.Cleaning {
				return false
			}
		}
		return true
	})
	l.checkpoint("held")
	l.create(&core.ConfigMap{ObjectMeta: labObject(ca.Name), Data: ca.Data})
	renewed := l.sharedStatus(2, false)
	w.mu.Lock()
	request, rev := w.request, w.revision
	w.mu.Unlock()
	for key, ep := range renewed.active {
		old, ok := pair.active[key]
		if !ok || ep.claim.UID != old.claim.UID || ep.claim.Generation <= old.claim.Generation || ep.claim.Spec.RequestID != request ||
			request == old.claim.Spec.RequestID || !gateway.ValidVersion(rev) || gateway.Compare(ep.version, rev) <= 0 || gateway.Compare(ep.endpoint, old.endpoint) <= 0 {
			t.Fatal("missing verified withdrawal before renewal")
		}
	}
	t.Log("both old declarations absent before Reserve at revision", rev)
	l.checkpoint("renewed")
	l.shrinkShared(g, first.waiting, !byPort)
	last := l.sharedStatus(1, false).active[id]
	l.unchanged(renewed.active[id], last)
	l.checkpoint("single")
	l.removePair(last)
	l.checkpoint("empty")
}
