//go:build integration && m2 && m4a2 && m4a4 && m4a5 && linux && amd64

package controller

import (
	"net/http"
	"slices"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The observer keeps a separate TLS client. Remove only the disposable
// manager's trust anchor and quiesce its reads before stopping a writer.
func (l *pairLab) disconnectDynamic(g *api.NATGateway) func() {
	ca := &core.ConfigMap{ObjectMeta: labObject(string(g.Spec.CARef))}
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(l.T, l.k.Delete(l.ctx, ca, client.Preconditions{UID: &ca.UID, ResourceVersion: &ca.ResourceVersion}))
	l.offline()
	return func() { l.create(&core.ConfigMap{ObjectMeta: labObject(ca.Name), Data: ca.Data}) }
}

// Build with CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly
// -tags=integration,m2,m4a2,m4a4,m4a5 -c -o bin/m4a5.test ./internal/controller.
// Only the operator advances checkpoints after independent WAN and LB checks.
func TestM4A5(t *testing.T) {
	runDynamicLab(t, "ENAT_M4A5", nil)
}

func runDynamicLab(t *testing.T, env string, cancel *claimBarrier) {
	l, cfg := openPair(t, labCase{
		env: env, dir: "/run/m4a2/", plugin: "0.10.0", checkpointTimeout: time.Hour,
		serviceReady: dualServiceReady, wan6: "3ffe:6e61:7404::3", vip6: dualVIP6, dynamic: true,
	})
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
	l.preflight()
	manager := fixtureManagerConfig(t, cfg, true)
	checkPairAdmission(t, manager, l.k, &l.svc)
	g := l.gateway(dev, cred)
	seedSnapshot(t, l.k, true)
	w := &renewalWitness{l: l}
	manager.Wrap(func(rt http.RoundTripper) http.RoundTripper { return renewalTransport{rt, w} })
	if cancel != nil {
		manager.Wrap(cancel.wrap)
	}
	start := l.startPair(cfg, manager)
	stop := start()
	defer func() { stop() }()
	l.confirmPair(g)
	if cancel != nil {
		l.cancelUnsubmitted(g, cancel)
	}
	l.createPair("m4a5", api.MappingGroup{})
	t4, u4, t6, u6 := dualKey{"IPv4", "TCP"}, dualKey{"IPv4", "UDP"}, dualKey{"IPv6", "TCP"}, dualKey{"IPv6", "UDP"}
	keys := []dualKey{t4, u4, t6, u6}
	waiting := l.protectedPair(false, true, keys...)
	restore := l.disconnectDynamic(g)
	before := l.writerID()
	if before == "" {
		t.Fatal("missing first writer")
	}
	stop()
	l.checkOffline(waiting)
	l.checkpoint("waiting")
	stop = start()
	l.wait("new writer", func() bool { now := l.writerID(); return now != "" && now != before })
	l.offline()
	restore()
	active := l.active(keys...)
	for k, ep := range active {
		old := waiting[k]
		old.endpoint, old.applied = ep.endpoint, ep.applied
		l.unchanged(old, ep)
	}
	l.checkpoint("reconnected")

	restore = l.disconnectDynamic(g)
	old := active[t4]
	w.mu.Lock()
	w.old, w.members = old, map[string]pairEndpoint{old.id: old}
	w.siblings = map[string]pairEndpoint{}
	for k, ep := range active {
		if k != t4 {
			w.siblings[ep.id] = ep
		}
	}
	w.mu.Unlock()
	l.checkpoint("invalidate")
	l.wait("real LB invalidation and retained entry", func() bool {
		var x VIPReservationClaim
		must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(&old.claim), &x))
		r := l.record(l.app)
		v := r.Entries[old.id]
		if x.UID != old.claim.UID || !x.Spec.equal(old.claim.Spec) || r.UID != old.journalUID || len(r.Entries) != len(active) ||
			v == nil || v.Version != old.version || v.Base != old.base || !v.matchesClaim(&x) || v.Withdrawn || v.RenewID != "" {
			t.Fatal("lost invalidated protection")
		}
		return claimConfirmed(&x, "Invalidated") && v.Invalidated && v.Cleaning
	})
	l.verifyDevice(active, false)
	l.checkpoint("held")
	restore()
	l.wait("recreated IPv4 TCP after renewal", func() bool {
		var a api.NATMapping
		must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &a))
		return slices.ContainsFunc(a.Status.Mappings, func(m api.MappingResult) bool {
			return m.MappingID == old.id && gateway.ValidVersion(m.MappingVersion) && gateway.Compare(m.MappingVersion, old.version) > 0
		})
	})
	renewed := l.active(keys...)
	w.mu.Lock()
	request, rev := w.request, w.revision
	w.old = pairEndpoint{}
	w.mu.Unlock()
	ep := renewed[t4]
	if ep.claim.UID != old.claim.UID || ep.claim.Generation <= old.claim.Generation || ep.claim.Spec.RequestID != request ||
		request == old.claim.Spec.RequestID || !gateway.ValidVersion(rev) || gateway.Compare(ep.version, rev) <= 0 || gateway.Compare(ep.endpoint, old.endpoint) <= 0 {
		t.Fatal("missing verified withdrawal before renewal")
	}
	for _, k := range []dualKey{u4, t6, u6} {
		l.unchanged(active[k], renewed[k])
	}
	t.Log("IPv4 TCP withdrawn before new Reserve at revision", rev)
	l.checkpoint("renewed")

	restore = l.offlineChange(g, func() { stop(); stop = start() }, renewed, func() {
		l.wait("revoke UDP policy", func() bool {
			var current api.NATGateway
			must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(g), &current))
			if current.UID != g.UID || current.DeletionTimestamp != nil || len(current.Spec.Policies) != 1 ||
				!slices.Equal(current.Spec.Policies[0].AllowedProtocols, []string{"TCP", "UDP"}) {
				t.Fatal("unexpected gateway policy")
			}
			current.Spec.Policies[0].AllowedProtocols = []string{"TCP"}
			err := l.k.Update(l.ctx, &current)
			if apierrors.IsConflict(err) {
				return false
			}
			must(t, err)
			return true
		})
	}, u4, u6)
	l.released(restore, renewed[u4], renewed[u6])
	tcp := l.active(t4, t6)
	l.unchanged(renewed[t4], tcp[t4])
	l.unchanged(renewed[t6], tcp[t6])
	l.checkpoint("tcp")
	if cancel == nil {
		l.removePair(tcp[t4], tcp[t6])
	} else {
		restore = l.offlineChange(g, func() { stop(); stop = start() }, tcp, func() {
			must(t, l.k.Delete(l.ctx, l.app, client.Preconditions{UID: &l.app.UID}))
		}, t4, t6)
		l.released(restore, tcp[t4], tcp[t6])
		l.checkRemoved()
	}
	l.checkpoint("empty")
}
