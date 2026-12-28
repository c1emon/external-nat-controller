//go:build integration && m4a2 && m4a3

package controller

import (
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// This literal is confined to the disposable, unrouted lab.
const firewallVIP6 = "3ffe:6e61:7403::40"

func firewallServiceReady(s *core.Service) bool {
	return dualServiceAt(s, firewallVIP6)
}

func firewallLabPolicies(g *api.NATGateway) {
	g.Spec.Policies[0].AllowedModes = []string{"DNAT", "Firewall"}
	// Authorize the negative case on the platform so that only the
	// Direct same-port constraint rejects it. No extra device permission.
	g.Spec.Policies = append(g.Spec.Policies, api.Policy{
		AllowedNamespaces: []api.Name{pairNS}, AllowedVIPCIDRs: []api.Name{firewallVIP6 + "/128"},
		AllowedModes: []string{"Firewall"}, AllowedProtocols: []string{"UDP"},
		AllowedServicePorts:  []intstr.IntOrString{intstr.FromInt(pairPort)},
		AllowedExternalPorts: []intstr.IntOrString{intstr.FromInt(8443)},
	})
}

func firewallMismatch() api.MappingGroup {
	service, external := intstr.FromInt(pairPort), intstr.FromInt(8443)
	return api.MappingGroup{ServicePorts: &service, ExternalPorts: &external, Families: []api.Family{"IPv6"}, Protocols: []api.Protocol{"UDP"}}
}

// New protection must follow the independent pre-Release observation for
// this protocol. Resource names are reused, Claim UIDs are not.
func protectedAfter(old, next pairEndpoint, revision string) bool {
	return old.journalUID == next.journalUID && old.claim.Name == next.claim.Name && old.claim.UID != next.claim.UID &&
		gateway.ValidVersion(revision) && gateway.Compare(revision, old.endpoint) > 0 &&
		gateway.Compare(next.base, revision) >= 0 && gateway.Compare(next.version, next.base) > 0 &&
		gateway.Compare(next.endpoint, next.version) >= 0
}

func TestFirewallLabGuards(t *testing.T) {
	s := dualLabService()
	if firewallServiceReady(s) {
		t.Fatal("accepted the previous ULA fixture")
	}
	s.Status.LoadBalancer.Ingress[0].IP = firewallVIP6
	if !firewallServiceReady(s) || dualServiceReady(s) || !gateway.DirectAddress(gateway.ParseAddress(firewallVIP6)) {
		t.Fatal("wrong lab scope")
	}
	g := &api.NATGateway{}
	g.Spec.IPv6 = &api.IPv6Config{Rules: []api.IPv6Rule{{CIDRs: []api.Name{firewallVIP6 + "/128"}, Mode: "Firewall"}}}
	g.Spec.Policies = []api.Policy{{AllowedExternalPorts: []intstr.IntOrString{intstr.FromInt(pairPort)}}}
	firewallLabPolicies(g)
	a := &api.NATMapping{}
	a.Namespace, a.Spec.Mappings = pairNS, []api.MappingGroup{firewallMismatch()}
	r := mapping.Request{Gateway: g, App: a, Service: s, Policy: &mapping.Policy{}}
	r.Resolve()
	if len(r.Choices) != 1 || len(r.Choices[0].Options) != 0 || r.Choices[0].Reason != "FirewallPortMismatch" {
		t.Fatal("port translation must fail before device checks")
	}
	a.Spec.Mappings[0].Protocols[0] = "TCP"
	r.Resolve()
	if len(r.Choices) != 1 || r.Choices[0].Reason != "Denied" {
		t.Fatal("extra platform permission extends beyond UDP")
	}
}

func TestFirewallLabReplacement(t *testing.T) {
	old, next := pairEndpoint{endpoint: "9"}, pairEndpoint{base: "10", version: "11", endpoint: "12"}
	old.claim.UID, next.claim.UID = "old", "new"
	if !protectedAfter(old, next, "10") || protectedAfter(old, next, "9") || protectedAfter(old, next, "11") {
		t.Fatal("replacement failed the withdrawal revision boundary")
	}
	next.claim.UID = old.claim.UID
	if protectedAfter(old, next, "10") {
		t.Fatal("replacement inherited the old Claim")
	}
}
