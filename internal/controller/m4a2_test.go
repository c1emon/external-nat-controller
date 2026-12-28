//go:build integration && m2 && m4a2 && linux && amd64

package controller

import (
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Build from the repository root for the disposable K3s VM only:
//
//	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly -tags=integration,m2,m4a2 -c -o bin/m4a2.test ./internal/controller
func TestM4A2(t *testing.T) {
	l, cfg := openPair(t, labCase{
		env: "ENAT_M4A2", dir: "/run/m4a2/", plugin: "0.8.1", checkpointTimeout: 10 * time.Minute,
		serviceReady: dualServiceReady, wan6: "fd40::2", vip6: dualVIP6,
	})
	g, start := l.prepare(cfg)
	stop := start()
	defer func() { stop() }()
	l.applyPair(g, "m4a2")
	port := intstr.FromInt(pairPort)
	group := func(f api.Family, ps ...api.Protocol) api.MappingGroup {
		return api.MappingGroup{ServicePorts: &port, Families: []api.Family{f}, Protocols: ps}
	}
	t4, u4, t6, u6 := dualKey{"IPv4", "TCP"}, dualKey{"IPv4", "UDP"}, dualKey{"IPv6", "TCP"}, dualKey{"IPv6", "UDP"}
	first := l.active(t4, u4, t6, u6)
	l.checkpoint("dual")
	l.outage(g, func() { stop(); stop = start() }, first, u6, group("IPv4"), group("IPv6", "TCP"))
	three := l.active(t4, u4, t6)
	for _, k := range []dualKey{t4, u4, t6} {
		l.unchanged(first[k], three[k])
	}
	l.checkpoint("three")
	l.released(func() { l.selectGroups(group("IPv4")) }, three[t6])
	v4 := l.active(t4, u4)
	for _, k := range []dualKey{t4, u4} {
		l.unchanged(first[k], v4[k])
	}
	l.checkpoint("ipv4")
	l.selectGroups(api.MappingGroup{IPs: []api.Name{dualVIP6, pairVIP}, ServicePorts: &port})
	restored := l.active(t4, u4, t6, u6)
	for _, k := range []dualKey{t4, u4} {
		l.unchanged(first[k], restored[k])
	}
	for _, k := range []dualKey{t6, u6} {
		if !first[k].recreated(restored[k]) {
			t.Fatal("IPv6 re-creation identity", k.protocol)
		}
	}
	l.checkpoint("restored")
	l.released(func() { l.selectGroups(group("IPv6")) }, restored[t4], restored[u4])
	v6 := l.active(t6, u6)
	for _, k := range []dualKey{t6, u6} {
		l.unchanged(restored[k], v6[k])
	}
	l.checkpoint("ipv6")
	l.removePair(v6[t6], v6[u6])
	l.checkpoint("empty")
}
