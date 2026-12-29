//go:build integration && m4a2

package controller

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
)

// TestDualStackPHP uses a single offline process to retain both simulated
// PF and real SQLite across requests and across the manager restart.
func TestDualStackPHP(t *testing.T) {
	peer, _ := dualPHP(t, "")
	runDualStack(t, peer)
}

func TestDualStackPHPFirewall(t *testing.T) {
	peer, facts := dualPHP(t, "firewall")
	runDualScenario(t, peer, facts)
}

func dualPHP(t *testing.T, mode string) (http.Handler, func(string)) {
	t.Helper()
	root, err := filepath.Abs("../../../opnsense-external-nat")
	must(t, err)
	_, err = os.Stat(filepath.Join(root, "tests/support/dual-wire.php"))
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	host, err := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{ .Endpoints.docker.Host }}").Output()
	must(t, err)
	socket := strings.TrimSpace(string(host))
	if !strings.HasPrefix(socket, "unix:///") {
		t.Fatal("local Docker socket required")
	}
	cmd := exec.CommandContext(ctx, "docker", "--host", socket, "run", "--rm", "-i", "--pull=never", "--network", "none",
		"--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-v", filepath.Join(root, "net")+":/work/net:ro", "-v", filepath.Join(root, "tests")+":/work/tests:ro",
		"-w", "/work", "php:8.3-cli-alpine", "php", "tests/support/dual-wire.php")
	if mode != "" {
		cmd.Args = append(cmd.Args, mode)
	}
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("PHP peer: %v", err)
		}
	})
	var mu sync.Mutex
	enc, dec := json.NewEncoder(in), json.NewDecoder(out)
	methods := map[string]string{"capabilities": "GET", "status": "GET", "interfaces": "POST", "observe": "GET", "check": "POST", "apply": "POST", "resume": "POST"}
	var fixture string
	setFixture := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		fixture = name
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "test" || p != "test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		action, ok := strings.CutPrefix(r.URL.Path, gateway.Root)
		if !ok || methods[action] != r.Method {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var reply struct {
			Status int
			Body   json.RawMessage
		}
		mu.Lock()
		defer mu.Unlock()
		request := []string{action, string(body)}
		if fixture != "" {
			request = append(request, fixture)
		}
		if err := enc.Encode(request); err != nil || dec.Decode(&reply) != nil || reply.Status < 200 || reply.Status > 599 {
			t.Errorf("PHP peer failed during %s", action)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.Status)
		_, _ = w.Write(reply.Body)
	}), setFixture
}

func TestDualStackPHPRebind(t *testing.T) {
	peer, facts := dualPHP(t, "")
	cfg, auth := gatewaytest.TLS(t, peer)
	c, err := gateway.New(cfg, auth)
	must(t, err)
	t.Cleanup(c.Close)
	ctx := t.Context()
	cap, err := c.Capabilities(ctx)
	must(t, err)
	if cap.Compatibility != "Full" || cap.Revision == nil {
		t.Fatal("expected offline Full fixture")
	}
	rev := *cap.Revision
	apply := func(create []gateway.Upsert, remove []string) {
		t.Helper()
		r, err := c.Apply(ctx, gateway.ApplyRequest{ExpectedRevision: rev, Upsert: create, Delete: remove})
		must(t, err)
		if r.Revision == nil || gateway.Compare(*r.Revision, rev) <= 0 || len(r.Results) != len(create)+len(remove) {
			t.Fatal("missing apply receipt")
		}
		for _, item := range r.Results {
			if (item.Operation == "Create" && item.Outcome != "Accepted") || (item.Operation == "Delete" && item.Outcome != "Deleted") {
				t.Fatal("unexpected apply outcome", item.Outcome)
			}
		}
		rev = *r.Revision
	}
	observe := func(fixture string, advance bool) (gateway.Declaration, gateway.Declaration) {
		t.Helper()
		facts(fixture)
		o, err := c.Observe(ctx)
		must(t, err)
		if o.Revision == nil || (!advance && *o.Revision != rev) || (advance && gateway.Compare(*o.Revision, rev) <= 0) ||
			o.Coverage.Runtime != (fixture != "unknown6") || len(o.Mappings) != 2 {
			t.Fatal("unexpected rebind revision or coverage", fixture)
		}
		rev = *o.Revision
		v4, v6 := o.Mappings[0], o.Mappings[1]
		if v4.Mapping.Family == "IPv6" {
			v4, v6 = v6, v4
		}
		if len(v4.Endpoints) != 1 || len(v6.Endpoints) != 1 || v6.Phase != "Active" {
			t.Fatal("lost endpoint history")
		}
		return v4, v6
	}
	m := gateway.Mapping{MappingID: "m4", Family: "IPv4", Protocol: "TCP", Interface: "wan", Mode: "DNAT", AddressType: "Static",
		ExternalAddress: "10.40.0.2", ExternalPort: 56301, TargetAddress: "10.92.0.40", TargetPort: 56301}
	m6 := m
	m6.MappingID, m6.Family, m6.ExternalAddress, m6.TargetAddress = "m6", "IPv6", "fd40::2", "fd92::40"
	apply([]gateway.Upsert{{Intent: "Create", Mapping: m}, {Intent: "Create", Mapping: m6}}, []string{})
	first, live := observe("up", false)
	observe("no4", true)
	for range 2 {
		v4, v6 := observe("unknown6", false)
		if v4.Phase != "Paused" || !slices.Equal(v4.Reasons, []string{"EvidenceIncomplete"}) || len(v4.Waiting) != 0 ||
			v6.Endpoints[0].Runtime.Result != "Unknown" || v6.Endpoints[0].EndpointVersion != live.Endpoints[0].EndpointVersion {
			t.Fatal("unexpected change under incomplete shared PF evidence")
		}
	}
	// The first follow-up fails after the response. The next receives the
	// same paused declaration and triggers a successful autonomous rebind.
	for _, fixture := range []string{"failAfterReply", "up"} {
		v4, _ := observe(fixture, false)
		if v4.Phase != "Paused" || len(v4.Reasons) != 0 || v4.Endpoints[0].EndpointVersion != first.Endpoints[0].EndpointVersion {
			t.Fatal("follow-up changed an already sent observation")
		}
	}
	v4, v6 := observe("up", true)
	if v4.Phase != "Active" || v4.MappingVersion != first.MappingVersion || v4.Endpoints[0].Runtime.Result != "Match" ||
		gateway.Compare(v4.Endpoints[0].EndpointVersion, first.Endpoints[0].EndpointVersion) <= 0 ||
		v6.Endpoints[0].EndpointVersion != live.Endpoints[0].EndpointVersion || v6.Endpoints[0].Runtime.Result != "Match" {
		t.Fatal("wrong rebind result")
	}
	// Apply also dispatches after its receipt. Removing the live peer leaves
	// the recovered IPv4 declaration eligible under the next lock.
	observe("no4", true)
	facts("up")
	apply([]gateway.Upsert{}, []string{"m6"})
	o, err := c.Observe(ctx)
	must(t, err)
	if o.Revision == nil || gateway.Compare(*o.Revision, rev) <= 0 || len(o.Mappings) != 1 ||
		o.Mappings[0].Phase != "Active" || o.Mappings[0].MappingVersion != first.MappingVersion {
		t.Fatal("missing post-apply rebind")
	}
	rev = *o.Revision
	apply([]gateway.Upsert{}, []string{"m4"})
}
