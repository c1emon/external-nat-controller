//go:build integration && m2 && m4a1 && linux

package controller

import (
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestM4A1(t *testing.T) {
	l, cfg := openPair(t, labCase{env: "ENAT_M4A1", dir: "/run/m4a1/", plugin: "0.7.0", checkpointTimeout: 8 * time.Minute, serviceReady: pairServiceReady})
	g, start := l.prepare(cfg)
	stop := start()
	defer func() { stop() }()
	l.applyPair(g, "m4a1")
	port := intstr.FromInt(pairPort)
	group := func(ps ...api.Protocol) api.MappingGroup { return api.MappingGroup{ServicePorts: &port, Protocols: ps} }
	tcp, udp := dualKey{"IPv4", "TCP"}, dualKey{"IPv4", "UDP"}
	first := l.active(tcp, udp)
	l.checkpoint("pair")
	l.outage(g, func() { stop(); stop = start() }, first, udp, group("TCP"))
	l.unchanged(first[tcp], l.active(tcp)[tcp])
	l.checkpoint("tcp")
	l.selectGroups(group("TCP", "UDP"))
	pair := l.active(tcp, udp)
	l.unchanged(first[tcp], pair[tcp])
	if !first[udp].recreated(pair[udp]) {
		l.Fatal("UDP re-creation identity")
	}
	l.checkpoint("restored")
	l.released(func() { l.selectGroups(group("UDP")) }, pair[tcp])
	l.unchanged(pair[udp], l.active(udp)[udp])
	l.checkpoint("udp")
	l.removePair(pair[udp])
	l.checkpoint("empty")
}
