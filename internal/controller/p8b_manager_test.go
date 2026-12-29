//go:build integration && m2 && linux

package controller

import (
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
)

func requireP8BNetwork(t *testing.T) {
	t.Helper()
	requireM2Network(t)
	self, err := os.Stat("/proc/self/ns/net")
	must(t, err)
	initNS, err := os.Stat("/proc/1/ns/net")
	must(t, err)
	lo, err := net.InterfaceByName("lo")
	must(t, err)
	routes, err := os.ReadFile("/proc/net/route")
	must(t, err)
	if os.SameFile(self, initNS) || lo.Flags&net.FlagUp == 0 || !strings.HasPrefix(string(routes), "Iface") {
		t.Fatal("P8B requires a separate lab network namespace")
	}
}

// TestP8B1 runs one size per disposable API. Only Service status is simulated.
// A failed run must stay isolated until the device is independently checked.
func TestP8B1(t *testing.T) {
	size := os.Getenv("ENAT_P8B1")
	switch size {
	case "":
		t.Skip("requires the disposable P8B lab")
	case "1", "8", "32", "100":
	default:
		t.Fatal("unexpected P8B size")
	}
	n, _ := strconv.Atoi(size)
	restart := os.Getenv("ENAT_P8B_RESTART")
	if restart != "" && restart != "1" {
		t.Fatal("unexpected restart mode")
	}
	requireP8BNetwork(t)
	const marker = "/run/m2/p8b.pending"
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	must(t, err)
	_, err = fmt.Fprintf(f, "manager=%d restart=%t\n", n, restart == "1")
	must(t, f.Close())
	must(t, err)
	// Run last, after manager and envtest cleanup. An interrupted or failed
	// run must block both P8B entry points until manual review.
	clean := false
	t.Cleanup(func() {
		if clean && !t.Failed() {
			must(t, os.Remove(marker))
		}
	})
	cfg, c := fixtureAPI(t, "10.40.0.1", false, "")
	seedSnapshot(t, c, false)
	l := &labFixture{T: t, ctx: t.Context(), k: c, reads: m2Reads}
	b := gateway.Binding{Provider: "OPNsense", Host: "127.0.0.1", Port: 9443, TLSServerName: "opnsense.internal", CARef: "m2-ca"}
	conf, cred := l.connectDevice("/run/m2/", b)
	g := setupDevice(t, c, conf, cred)
	g.Spec.TLSServerName = api.Name(b.TLSServerName)
	// Leave NATGateway timeouts and check interval at controller defaults.
	svc, app := p8bObjects(g, n)
	cap, err := l.device.Capabilities(l.ctx)
	must(t, err)
	limit := uint64(max(32, n))
	if cap.Compatibility != "Full" || !slices.Contains(cap.Permissions, "Read") || !slices.Contains(cap.Permissions, "Write") ||
		cap.Limits.MaxMappings != limit || cap.Limits.MaxEndpoints != limit || cap.Limits.MaxBatch != 8 ||
		len(cap.Profiles) != 1 || len(cap.Profiles[0].MultipleExternalEntries) != 0 ||
		!cap.Supports(gateway.Mapping{Family: "IPv4", Protocol: "TCP", Mode: "DNAT", AddressType: "Static"}) {
		t.Fatal("incompatible P8B lab capabilities")
	}
	t.Logf("P8B size=%d maxMappings=%d maxEndpoints=%d maxBatch=%d", n, cap.Limits.MaxMappings, cap.Limits.MaxEndpoints, cap.Limits.MaxBatch)
	l.empty()
	startManager := func() func() {
		return startLabManager(t, cfg, cfg, Options{Namespace: "default", Controller: "admin", writeGateway: g.Name})
	}
	stop := startManager()
	defer func() { stop() }()
	l.create(&core.ConfigMap{ObjectMeta: labObject(PolicyName), Data: map[string]string{"policy.yaml": fixturePolicy("Independent")}})
	l.confirm(g)
	l.create(svc)
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: p8bVIP}}
	must(t, c.Status().Update(l.ctx, svc))

	defer func() {
		if t.Failed() {
			t.Logf("P8B failed size=%d reason=%s listed=%d; keep lab isolated", n, app.Status.Reason, len(app.Status.Mappings))
		}
	}()
	l.p8bCreate(app, n)
	rev := l.p8bCheck(svc, app)
	indices := slices.Compact([]int{0, n / 2, n - 1})
	probe := func(phase string) {
		t.Logf("P8B size=%d phase=%s", n, phase)
		for _, i := range indices {
			p8bEcho(t, n, i)
		}
		dialM2(t, wan+":19999", "")
	}
	probe("active")
	if restart == "1" {
		before := l.p8bStop(stop, g, svc, app, rev)
		probe("stopped")
		stop = l.p8bRestart(svc, app, rev, before, startManager)
		probe("restarted")
	}
	l.p8bDelete(app, n)
	l.empty()
	for _, i := range indices {
		dialM2(t, fmt.Sprintf("%s:%d", wan, 20000+i), "")
	}
	t.Logf("P8B size=%d clean", n)
	clean = true
}

func p8bEcho(t *testing.T, n, i int) {
	t.Helper()
	var nonce [3]byte
	_, err := rand.Read(nonce[:])
	must(t, err)
	want := fmt.Sprintf("p8b%03d%03d%x\n", n, i, nonce)
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", wan, 20000+i), 3*time.Second)
	must(t, err)
	defer conn.Close()
	must(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
	_, err = io.WriteString(conn, want)
	must(t, err)
	var got [16]byte
	_, err = io.ReadFull(conn, got[:])
	must(t, err)
	if string(got[:]) != want {
		t.Fatal("unexpected WAN echo")
	}
	t.Logf("P8B size=%d sample=%d target=%d echo=%s", n, i, 30000+i, want[:15])
}
