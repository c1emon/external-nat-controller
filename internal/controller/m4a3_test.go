//go:build integration && m2 && m4a2 && m4a3 && linux && amd64

package controller

import (
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Build for the disposable K3s VM only. The actual LB owns every receipt.
//
//	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly -tags=integration,m2,m4a2,m4a3 -c -o bin/m4a3.test ./internal/controller
func TestM4A3(t *testing.T) {
	runFirewallLab(t, "ENAT_M4A3", "0.9.0")
}

func TestM4A6Firewall(t *testing.T) {
	runFirewallLab(t, "ENAT_M4A6_FIREWALL", "0.10.0")
}

func runFirewallLab(t *testing.T, env, plugin string) {
	l, cfg := openPair(t, labCase{
		env: env, dir: "/run/m4a2/", plugin: plugin, checkpointTimeout: 10 * time.Minute,
		serviceReady: firewallServiceReady, wan6: "fd40::2", vip6: firewallVIP6, firewall: true,
	})
	g, start := l.prepare(cfg)
	firewallLabPolicies(g)
	stop := start()
	defer func() { stop() }()
	l.applyPair(g, "m4a3")
	t4, u4, t6, u6 := dualKey{"IPv4", "TCP"}, dualKey{"IPv4", "UDP"}, dualKey{"IPv6", "TCP"}, dualKey{"IPv6", "UDP"}
	first := l.active(t4, u4, t6, u6)
	l.checkpoint("dual")

	mode := func(from, to string) {
		l.wait("switch IPv6 to "+to, func() bool {
			var current api.NATGateway
			must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(g), &current))
			v6 := current.Spec.IPv6
			if current.UID != g.UID || current.DeletionTimestamp != nil || v6 == nil || len(v6.Rules) != 1 ||
				len(v6.Rules[0].CIDRs) != 1 || v6.Rules[0].CIDRs[0] != firewallVIP6+"/128" || v6.Rules[0].Mode != from {
				t.Fatal("unexpected gateway or IPv6 mode")
			}
			v6.Rules[0].Mode = to
			err := l.k.Update(l.ctx, &current)
			if apierrors.IsConflict(err) {
				return false
			}
			must(t, err)
			return true
		})
	}
	active := func(direct bool, six ...dualKey) map[dualKey]pairEndpoint {
		now := l.activeMode(direct, append([]dualKey{t4, u4}, six...)...)
		for _, k := range []dualKey{t4, u4} {
			l.unchanged(first[k], now[k])
		}
		var claims VIPReservationClaimList
		must(t, l.k.List(l.ctx, &claims))
		if len(claims.Items) != len(now) {
			t.Fatal("unexpected extra Claim")
		}
		return now
	}
	switched := func(old map[dualKey]pairEndpoint, direct bool, change func()) map[dualKey]pairEndpoint {
		proof := l.releaseReceipts(change, old[t6], old[u6])
		now := active(direct, t6, u6)
		for _, k := range []dualKey{t6, u6} {
			if old[k].id == now[k].id || !protectedAfter(old[k], now[k], proof[old[k].claim.Name]) {
				t.Fatal("IPv6 replacement did not follow verified withdrawal", k.protocol)
			}
		}
		return now
	}

	// While management is offline both old DNAT paths must still be
	// protected, even after a fresh writer takes over the mixed journal.
	restore := l.offlineChange(g, func() { stop(); stop = start() }, first, func() { mode("DNAT", "Firewall") }, t6, u6)
	wall := switched(first, true, restore)
	l.checkpoint("firewall")

	port := intstr.FromInt(pairPort)
	v4 := api.MappingGroup{ServicePorts: &port, Families: []api.Family{"IPv4"}}
	tcp6 := api.MappingGroup{ServicePorts: &port, Families: []api.Family{"IPv6"}, Protocols: []api.Protocol{"TCP"}}
	proof := l.released(func() { l.selectGroups(v4, tcp6) }, wall[u6])
	l.unchanged(wall[t6], active(true, t6)[t6])
	l.checkpoint("tcp")

	l.selectGroups(v4, tcp6, firewallMismatch())
	l.unchanged(wall[t6], active(true, t6)[t6])
	var app api.NATMapping
	must(t, l.k.Get(l.ctx, client.ObjectKeyFromObject(l.app), &app))
	var rejected int
	for _, d := range app.Status.Decisions {
		if d.Index == 2 && d.Family == "IPv6" && d.Protocol == "UDP" && d.Reason == "FirewallPortMismatch" && d.Eligible == "False" {
			rejected++
		}
	}
	if app.UID != l.app.UID || app.Status.ObservedGeneration != app.Generation || len(app.Status.Decisions) != 4 || rejected != 1 {
		t.Fatal("missing IPv6 UDP FirewallPortMismatch")
	}
	l.Log("IPv6 UDP 8443 to 56301 rejected with FirewallPortMismatch")
	l.checkpoint("mismatch")

	l.selectGroups(api.MappingGroup{ServicePorts: &port})
	restored := active(true, t6, u6)
	l.unchanged(wall[t6], restored[t6])
	if !wall[u6].recreated(restored[u6]) || !protectedAfter(wall[u6], restored[u6], proof[wall[u6].claim.Name]) {
		t.Fatal("IPv6 UDP recreation identity")
	}
	l.checkpoint("restored")

	back := switched(restored, false, func() { mode("Firewall", "DNAT") })
	for _, k := range []dualKey{t6, u6} {
		if !first[k].recreated(back[k]) {
			t.Fatal("IPv6 DNAT recreation identity", k.protocol)
		}
	}
	l.checkpoint("dnat")
	l.removePair(back[t4], back[u4], back[t6], back[u6])
	l.checkpoint("empty")
}
