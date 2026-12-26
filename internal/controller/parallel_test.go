//go:build integration

package controller

import (
	"net/http"
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
)

// A stalled remote read must not hold the shared journal lock or prevent
// another gateway from completing its own round on the same controller.
func TestIndependentGatewayReads(t *testing.T) {
	e, fast, device := emptyDevice(t)
	ctx := t.Context()
	slowDevice := gatewaytest.New()
	entered := make(chan struct{})
	release := make(chan struct{})
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == gateway.Root+"capabilities" {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		slowDevice.ServeHTTP(w, r)
	}))
	cfg.CARef = "slow-ca"
	auth.CARef = cfg.CARef
	slow := namedDevice(t, e.Client, cfg, auth, "slow", "slow-api")
	must(t, e.Client.Create(ctx, slow))
	done := make(chan error, 1)
	go func() {
		_, err := e.process(ctx, Batch{Name: slow.Name, Gateway: slow}, Options{writeGateways: []string{fast.Name, slow.Name}})
		done <- err
	}()
	defer func() { close(release); must(t, <-done) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first read never started")
	}
	drive(t, e, fast)
	if len(device.Calls()) == 0 || fast.Status.Revision == "" || fast.Status.PendingRound != "" {
		t.Fatal("second gateway blocked")
	}
	select {
	case err := <-done:
		done <- err
		t.Fatal("first round did not remain blocked")
	default:
	}
}
