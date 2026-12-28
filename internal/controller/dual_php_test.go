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
	"strings"
	"sync"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
)

// TestDualStackPHP uses a single offline process to retain both simulated
// PF and real SQLite across requests and across the manager restart.
func TestDualStackPHP(t *testing.T) {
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
	methods := map[string]string{"capabilities": "GET", "status": "GET", "interfaces": "POST", "observe": "GET", "check": "POST", "apply": "POST"}
	runDualStack(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if err := enc.Encode([2]string{action, string(body)}); err != nil || dec.Decode(&reply) != nil || reply.Status < 200 || reply.Status > 599 {
			t.Errorf("PHP peer failed during %s", action)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.Status)
		_, _ = w.Write(reply.Body)
	}))
}
