//go:build integration && m4a2

package controller

import (
	"slices"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
)

const dualVIP6 = "fd88:92::40"

func dualServiceReady(s *core.Service) bool {
	return dualServiceAt(s, dualVIP6)
}

func dualServiceAt(s *core.Service, vip6 string) bool {
	if !labServiceReady(s) || s.Spec.IPFamilyPolicy == nil || *s.Spec.IPFamilyPolicy != core.IPFamilyPolicyRequireDualStack ||
		len(s.Spec.ClusterIPs) != 2 || len(s.Spec.IPFamilies) != 2 ||
		!slices.Contains(s.Spec.IPFamilies, core.IPv4Protocol) || !slices.Contains(s.Spec.IPFamilies, core.IPv6Protocol) ||
		len(s.Status.LoadBalancer.Ingress) != 2 {
		return false
	}
	var v4, v6 bool
	for _, x := range s.Status.LoadBalancer.Ingress {
		switch gateway.ParseAddress(x.IP).String() {
		case pairVIP:
			v4 = true
		case vip6:
			v6 = true
		}
	}
	return v4 && v6
}

func dualLabService() *core.Service {
	s := new(core.Service)
	s.Name, s.Namespace, s.UID = pairService, pairNS, "one"
	class, policy := fixtureLBClass, core.IPFamilyPolicyRequireDualStack
	s.Spec = core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, LoadBalancerClass: &class, ExternalTrafficPolicy: core.ServiceExternalTrafficPolicyLocal,
		IPFamilyPolicy: &policy, IPFamilies: []core.IPFamily{core.IPv4Protocol, core.IPv6Protocol}, ClusterIPs: []string{"10.96.0.2", "fd96::2"},
		Ports: []core.ServicePort{{Port: pairPort, Protocol: "TCP"}, {Port: pairPort, Protocol: "UDP"}}}
	s.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: "fd88:92:0::40"}, {IP: pairVIP}}
	return s
}

func TestDualLabGuards(t *testing.T) {
	s := dualLabService()
	if !dualServiceReady(s) || pairServiceReady(s) {
		t.Fatal("dual-stack fixture mismatch")
	}
	for _, bad := range []string{"fd92::40", pairVIP, "", "fd88:92::41"} {
		x := s.DeepCopy()
		x.Status.LoadBalancer.Ingress[0].IP = bad
		if dualServiceReady(x) {
			t.Fatal("wrong or missing IPv6 VIP accepted")
		}
	}
	fault := "PortUnavailable"
	s.Status.LoadBalancer.Ingress[0].Ports = []core.PortStatus{{Protocol: "UDP", Port: pairPort, Error: &fault}}
	if dualServiceReady(s) {
		t.Fatal("failed IPv6 port accepted")
	}
	s.Status.LoadBalancer.Ingress[0].Ports = nil
	*s.Spec.IPFamilyPolicy = core.IPFamilyPolicyPreferDualStack
	if dualServiceReady(s) {
		t.Fatal("weak family policy accepted")
	}
}
