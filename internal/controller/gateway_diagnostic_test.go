package controller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestProbeDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		stage, before, after, want string
	}{
		{"capabilities", `"revision":"10"`, `"revision":null`, "failure=MissingRevision"},
		{"status", `"health":"Ready"`, `"health":"Unknown"`, "failure=Health"},
		{"status", `"retiring":false`, `"retiring":true`, "failure=Protection"},
		{"observe", `"runtime":true`, `"runtime":false`, "failure=Coverage"},
		{"interfaces", `"state":"Ready"`, `"state":"Unknown"`, "failure=InterfaceUnknown"},
		{"check", `"revision":"10"`, `"revision":"11"`, "failure=RevisionMismatch expectedRevision=10 receivedRevision=11"},
		{"observeRetry", `"revision":"10"`, `"revision":"12"`, "failure=RevisionMismatch expectedRevision=10 receivedRevision=12"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			device := gatewaytest.New()
			cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				device.ServeHTTP(rec, r)
				body := rec.Body.String()
				stage := strings.TrimPrefix(r.URL.Path, g.Root)
				if tc.stage == "observeRetry" && stage == "check" {
					body = `{"apiVersion":"v1","revision":"10","results":[]}`
				}
				if stage == "observe" && len(device.Calls()) > 3 {
					stage = "observeRetry"
				}
				if stage == tc.stage {
					body = strings.ReplaceAll(body, tc.before, tc.after)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(rec.Code)
				_, _ = w.Write([]byte(body))
			}))
			client, err := g.New(cfg, auth)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var buf bytes.Buffer
			var d probeDiagnostic
			f := d.probe(t.Context(), client, candidates())
			new(Engine).reportProbe(slog.New(slog.NewTextHandler(&buf, nil)), &api.NATGateway{}, d, f)
			if !strings.Contains(buf.String(), "stage="+tc.stage+" ") || !strings.Contains(buf.String(), tc.want) {
				t.Fatal("missing failure details", buf.String())
			}
			if strings.Contains(tc.want, "RevisionMismatch") && (!f.InvalidatedRead || f.Revision != "" || f.Reason != "GatewayUnknown") {
				t.Fatal("cross-revision evidence remained usable")
			}
		})
	}
}

// Replay the plugin's failed observe envelope without assuming why the
// device could not collect evidence. Only the next full probe can recover.
func incompleteObservation(t *testing.T) mapping.Facts {
	t.Helper()
	device := gatewaytest.New()
	var injected atomic.Bool
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == g.Root+"observe" && !injected.Swap(true) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","revision":null,"error":{"code":"EvidenceIncomplete"}}`))
			return
		}
		device.ServeHTTP(w, r)
	}))
	client, err := g.New(cfg, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var d probeDiagnostic
	f := d.probe(t.Context(), client, nil)
	if !f.Failed || f.Reason != "GatewayUnknown" || f.Revision != "" || d.stage != "observe" ||
		d.httpStatus != 503 || d.failure != "EvidenceIncomplete" {
		t.Fatalf("unexpected observe failure: %s %+v", f.Reason, d)
	}
	if next := d.probe(t.Context(), client, nil); next.Reason != "" || next.Revision == "" || d.failure != "" || d.httpStatus != 0 {
		t.Fatalf("failed to recover on complete probe: %s %+v", next.Reason, d)
	}
	return f
}

func TestProbeDiagnosticTransitions(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	e, gw := new(Engine), new(api.NATGateway)
	gw.Name = "primary"
	rev, secret := "10", "private-value"
	d := probeDiagnostic{stage: "interfaces"}
	d.recordError(&g.HTTPError{Code: secret, Revision: &secret, Status: 503})
	f := mapping.Facts{Reason: "GatewayUnknown",
		Status: g.Status{Health: secret, ChangeToken: &secret},
		Observation: g.Observation{Header: g.Header{Revision: &rev},
			Mappings: []g.Declaration{{Mapping: g.Mapping{MappingID: secret},
				Endpoints: []g.Endpoint{{Address: secret, Runtime: g.Runtime{Result: "Missing"}}}}},
			Protection: g.Protection{Incidents: []g.Incident{{Reason: secret}}}}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { e.reportProbe(log, gw, d, f) })
	}
	wg.Wait()
	other := gw.DeepCopy()
	other.Name = "secondary"
	e.reportProbe(log, other, d, f)
	e.reportProbe(log, gw, d, mapping.Facts{})
	e.reportProbe(log, gw, d, f)
	gw.UID = "replacement"
	e.reportProbe(log, gw, d, f)
	d = probeDiagnostic{stage: "status"}
	d.recordError(errors.Join(g.ErrTransport, context.DeadlineExceeded, errors.New(secret)))
	e.reportProbe(log, gw, d, f)
	out := buf.String()
	if strings.Contains(out, secret) || strings.Count(out, "\n") != 5 || strings.Count(out, "httpStatus=503") != 4 ||
		!strings.Contains(out, "failure=Timeout") || !strings.Contains(out, "observeProtection=Incident") ||
		!strings.Contains(out, "runtimeMissing=1") {
		t.Fatal("diagnostics must be redacted and emitted once per gateway and failure transition")
	}
}
