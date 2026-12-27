//go:build integration && m2 && linux

package controller

import (
	"context"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	wan  = "10.40.0.2"
	vipA = "10.50.0.10"
	vipB = "10.50.0.11"
)

type labM2 struct {
	*testing.T
	ctx    context.Context
	k      client.Client
	device *gateway.Client
	events watch.Interface
	tag    string // one active PF rule pair in this lab
}

func TestM2(t *testing.T) {
	stage := os.Getenv("ENAT_M2")
	switch stage {
	case "":
		t.Skip("requires the disposable M2 lab")
	case "access", "forward", "handoff", "full":
	default:
		t.Fatal("unknown M2 stage")
	}
	requireM2Network(t)
	// The isolated network intentionally has no default route.
	cfg, c := localAPIAt(t, "10.40.0.1", false)
	seedSnapshot(t, c, false)
	l := &labM2{T: t, ctx: t.Context(), k: c}
	g := l.gateway()
	l.preflight()
	var opts envtest.WebhookInstallOptions
	hook := install(t, &opts)
	m, err := NewManager(cfg, "default", "0", hook)
	must(t, err)
	must(t, Wire(m, Options{Namespace: "default", Controller: "admin", writeGateway: g.Name}))
	ctx, cancel := context.WithCancel(l.ctx)
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	defer func() {
		cancel()
		must(t, <-done)
		if t.Failed() {
			t.Log("keep VIPs isolated, discard the entire lab before retrying")
		}
	}()
	must(t, opts.Install(cfg))
	eventually(t, "webhook", func() bool { return hook.StartedChecker()(nil) == nil })
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": "defaultFamilies: [IPv4]\nvipReservation: {default: Independent}"}})
	l.confirm(g)
	if stage != "access" {
		wc, err := client.NewWithWatch(cfg, client.Options{Scheme: m.GetScheme()})
		must(t, err)
		l.events, err = wc.Watch(l.ctx, &core.SecretList{}, client.InNamespace("default"), client.HasLabels{purpose})
		must(t, err)
		defer l.events.Stop()
		l.forward(stage)
	} else {
		l.empty()
	}
}

func labObject(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "default"}
}
func (l *labM2) create(o client.Object) {
	l.Helper()
	must(l.T, l.k.Create(l.ctx, o))
}
func (l *labM2) wait(label string, ok func() bool) {
	l.Helper()
	for end := time.Now().Add(100 * time.Second); time.Now().Before(end); {
		if ok() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	l.Fatal(label)
}

func (l *labM2) gateway() *api.NATGateway {
	read := func(name string) []byte {
		path := "/run/m2/" + name
		s, err := os.Lstat(path)
		must(l.T, err)
		if !s.Mode().IsRegular() || s.Mode().Perm() != 0600 {
			l.Fatal("unsafe lab file")
		}
		b, err := os.ReadFile(path)
		must(l.T, err)
		return b
	}
	user, pass, ok := strings.Cut(string(read("api")), ":")
	if !ok {
		l.Fatal("invalid lab credentials")
	}
	b := gateway.Binding{Provider: "OPNsense", Host: "127.0.0.1", Port: 9443, TLSServerName: "opnsense.internal", CARef: "m2-ca"}
	cfg := gateway.Config{Binding: b, CAPEM: read("ca.crt"), ReadTimeout: 20 * time.Second}
	cred := gateway.Credentials{Binding: b, Type: string(core.SecretTypeBasicAuth), Username: user, Password: pass}
	dev, err := gateway.New(cfg, cred)
	must(l.T, err)
	l.device = dev
	l.Cleanup(dev.Close)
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
	if f.Reason != "" || cap.PluginVersion != "0.6.7" || cap.PlatformVersion != "26.7" || cap.Compatibility != "Full" || !profile(cap) || !slices.Equal(cap.Permissions, []string{"Read", "Write"}) || !f.Available[wan] || f.Decisions[m.MappingID] != "Allow" || cap.Limits.MaxEndpoints != 1 || cap.Limits.MaxMappings != 1 {
		l.Log("health", f.Status.Health, "protected", gatewayProtectionActive(f.Status.Protection), gatewayProtectionActive(f.Observation.Protection), "coverage", f.Observation.Coverage)
		l.Fatalf("preflight reason=%q compatibility=%q available=%v decision=%q", f.Reason, cap.Compatibility, f.Available[wan], f.Decisions[m.MappingID])
	}
	l.empty()
	l.Log("M2.2 TLS, Full, Read/Write, protection, limits, interfaces and check passed")
}

func (l *labM2) empty() {
	l.Helper()
	s := readLab(l, l.device.Status)
	v := readLab(l, l.device.Observe)
	if !clearView(v) || !gatewayProtectionActive(v.Protection) || len(v.Mappings) != 0 || s.Health != "Ready" || !gatewayProtectionActive(s.Protection) || s.Usage.Mappings == nil || *s.Usage.Mappings != 0 || s.Usage.Endpoints == nil || *s.Usage.Endpoints != 0 || s.Revision == nil || v.Revision == nil || *s.Revision != *v.Revision {
		l.Fatal("expected healthy empty device")
	}
	l.Log("empty device at revision", *s.Revision)
}

func (l *labM2) confirm(g *api.NATGateway) {
	l.create(g)
	key := client.ObjectKeyFromObject(g)
	condition := func(name string) bool { return meta.IsStatusConditionTrue(g.Status.Conditions, name) }
	l.wait("unconfirmed gateway", func() bool {
		must(l.T, l.k.Get(l.ctx, key, g))
		return hasNATFinalizer(g) && g.Status.ConfirmationID != "" && condition("Connected") && condition("Compatible") && condition("PermissionsValid")
	})
	if g.Status.GatewayUID != string(g.UID) || g.Status.Connection != connection(g.Spec) || g.Status.ConfirmedBy != "" || condition("AccessConfirmed") || condition("Ready") {
		l.Fatal("unexpected gateway identity or authorization")
	}
	l.empty()
	a := &api.NATGatewayAction{ObjectMeta: metav1.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}
	l.create(a)
	l.wait("confirmed gateway", func() bool {
		must(l.T, l.k.Get(l.ctx, key, g))
		return g.Status.ConfirmedBy == string(a.UID) && condition("AccessConfirmed") && condition("Ready")
	})
	l.Log("M2.2 gateway identity and confirmation passed")
}

// This observer runs alongside the controller. Retry only a temporary 503
// on an independent read, respecting the gateway's retry window.
func readLab[T gateway.Status | gateway.Observation](l *labM2, read func(context.Context) (T, error)) T {
	l.Helper()
	for i := 0; ; i++ {
		result, err := read(l.ctx)
		if err == nil {
			return result
		}
		h, ok := err.(*gateway.HTTPError)
		if !ok || h.Status != 503 || i >= 2 {
			l.Fatal(err)
		}
		delay := max(time.Second, time.Until(h.Retry.All))
		if delay > 10*time.Second {
			l.Fatal("gateway retry exceeds lab window")
		}
		l.Log("observer 503, retrying read after", delay)
		time.Sleep(delay)
	}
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
