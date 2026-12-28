//go:build integration && m2 && linux

package controller

import (
	"net"
	"os"
	"slices"
	"strings"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	vipA = "10.50.0.10"
	vipB = "10.50.0.11"
)

type labM2 struct {
	*labFixture
	events watch.Interface
	tag    string // one active PF rule pair in this lab
}

func TestM2(t *testing.T) {
	stage := os.Getenv("ENAT_M2")
	switch stage {
	case "":
		t.Skip("requires the disposable M2 lab")
	case "access", "forward", "handoff", "full", "recovery":
	default:
		t.Fatal("unknown M2 stage")
	}
	requireM2Network(t)
	// The isolated network intentionally has no default route.
	cfg, c := localAPIAt(t, "10.40.0.1", false)
	seedSnapshot(t, c, false)
	l := &labM2{labFixture: &labFixture{T: t, ctx: t.Context(), k: c, reads: m2Reads}}
	g := l.gateway()
	l.preflight()
	start := func() func() {
		return startLabManager(t, cfg, cfg, Options{Namespace: "default", Controller: "admin", writeGateway: g.Name})
	}
	stop := start()
	defer func() {
		stop()
		if t.Failed() {
			t.Log("keep VIPs isolated, discard the entire lab before retrying")
		}
	}()
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": "defaultFamilies: [IPv4]\nvipReservation: {default: Independent}"}})
	l.confirm(g)
	if stage != "access" {
		wc, err := client.NewWithWatch(cfg, client.Options{Scheme: c.Scheme()})
		must(t, err)
		l.events, err = wc.Watch(l.ctx, &core.SecretList{}, client.InNamespace("default"), client.HasLabels{purpose})
		must(t, err)
		defer l.events.Stop()
		var restart func()
		if stage == "recovery" {
			restart = func() { stop(); stop = start() }
		}
		l.forward(stage, restart)
	} else {
		l.empty()
	}
}

func (l *labM2) gateway() *api.NATGateway {
	b := gateway.Binding{Provider: "OPNsense", Host: "127.0.0.1", Port: 9443, TLSServerName: "opnsense.internal", CARef: "m2-ca"}
	cfg, cred := l.connectDevice("/run/m2/", b)
	g := setupDevice(l.T, l.k, cfg, cred)
	g.Spec.TLSServerName = api.Name(b.TLSServerName)
	g.Spec.Timeouts = &api.Timeouts{Read: "20s", Write: "45s"}
	g.Spec.CheckInterval = "3s"
	g.Spec.ExternalIPGroups[0].Addresses = []api.Name{wan}
	p := &g.Spec.Policies[0]
	p.AllowedNamespaces = []api.Name{"default"}
	p.AllowedVIPCIDRs = []api.Name{vipA + "/32", vipB + "/32"}
	p.AllowedExternalPorts = []intstr.IntOrString{intstr.FromInt(8443)}
	p.AllowedServicePorts = []intstr.IntOrString{intstr.FromInt(443)}
	return g
}

func (l *labM2) preflight() {
	m := gateway.Mapping{MappingID: "probe-a", Interface: "wan", Family: "IPv4", Mode: "DNAT", Protocol: "TCP", AddressType: "Static", ExternalAddress: wan, ExternalPort: 8443, TargetAddress: vipA, TargetPort: 443}
	f := probe(l.ctx, l.device, []mapping.Request{{Choices: []mapping.Choice{{Options: []mapping.Candidate{{Mapping: m}}}}}})
	cap := f.Capabilities
	if f.Reason != "" || cap.PluginVersion != "0.6.7" || cap.PlatformVersion != "26.7" || cap.Compatibility != "Full" || !cap.Supports(m) || !slices.Equal(cap.Permissions, []string{"Read", "Write"}) || f.CheckBlock(m) != "" || f.Decisions[m.MappingID] != "Allow" || cap.Limits.MaxEndpoints != 1 || cap.Limits.MaxMappings != 1 {
		l.Log("health", f.Status.Health, "protected", gatewayProtectionActive(f.Status.Protection), gatewayProtectionActive(f.Observation.Protection), "coverage", f.Observation.Coverage)
		l.Fatalf("preflight reason=%q compatibility=%q checkBlock=%q decision=%q", f.Reason, cap.Compatibility, f.CheckBlock(m), f.Decisions[m.MappingID])
	}
	l.empty()
	l.Log("M2.2 TLS, Full, Read/Write, protection, limits, interfaces and check passed")
}

func requireM2Network(t *testing.T) {
	t.Helper()
	links, err := net.Interfaces()
	must(t, err)
	link, err := net.InterfaceByName("wan0")
	must(t, err)
	addrs, err := link.Addrs()
	must(t, err)
	if len(links) != 2 || link.Flags&net.FlagUp == 0 ||
		!slices.ContainsFunc(links, func(l net.Interface) bool { return l.Name == "lo" && l.Flags&net.FlagLoopback != 0 }) ||
		!slices.ContainsFunc(addrs, func(a net.Addr) bool { return a.String() == "10.40.0.1/24" }) {
		t.Fatal("unexpected lab network")
	}
	routes, err := os.ReadFile("/proc/net/route")
	must(t, err)
	for _, route := range strings.Split(strings.TrimSpace(string(routes)), "\n")[1:] {
		fields := strings.Fields(route)
		if len(fields) < 8 || fields[0] != "wan0" || fields[7] == "00000000" {
			t.Fatal("unexpected route in isolated lab")
		}
	}
	dir, err := os.Lstat("/run/m2")
	must(t, err)
	if !dir.IsDir() || dir.Mode().Perm() != 0700 {
		t.Fatal("unsafe lab directory")
	}
}
