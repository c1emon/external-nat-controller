//go:build integration

package controller

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/util/cert"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

func TestWebhookTLS(t *testing.T) {
	for _, tc := range []struct {
		mode, host string
	}{
		{"projected", "external-nat-webhook.external-nat-system.svc"},
		{"vm", "admission.example.test"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			// Simulate the kubelet ..data switch or two VM file renames.
			publish := func(crt, key []byte) {
				t.Helper()
				stage, err := os.MkdirTemp(dir, "version-")
				must(err)
				for name, data := range map[string][]byte{"tls.crt": crt, "tls.key": key} {
					path := filepath.Join(stage, name)
					must(os.WriteFile(path, data, 0600))
					target := filepath.Join(dir, name)
					if tc.mode == "vm" {
						must(os.Rename(path, target))
					} else if _, err := os.Lstat(target); os.IsNotExist(err) {
						must(os.Symlink(filepath.Join("..data", name), target))
					}
				}
				if tc.mode == "projected" {
					tmp := filepath.Join(dir, "..data_tmp")
					must(os.Symlink(stage, tmp))
					must(os.Rename(tmp, filepath.Join(dir, "..data")))
				}
			}

			old, oldKey, err := cert.GenerateSelfSignedCertKey(tc.host, nil, nil)
			must(err)
			next, nextKey, err := cert.GenerateSelfSignedCertKey(tc.host, nil, nil)
			must(err)
			roots := func(chains ...[]byte) *x509.CertPool {
				pool := x509.NewCertPool()
				for _, chain := range chains {
					certs, err := cert.ParseCertsPEM(chain)
					must(err)
					pool.AddCert(certs[1]) // trust only the CA, not the leaf
				}
				return pool
			}
			oldCA, newCA, both := roots(old), roots(next), roots(old, next)

			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			must(err)
			addr := listener.Addr().(*net.TCPAddr)
			must(listener.Close())
			opts := webhook.Options{Host: addr.IP.String(), Port: addr.Port, CertDir: dir}
			publish(old, nextKey)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			err = webhook.NewServer(opts).Start(ctx)
			cancel()
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("mismatched key did not prevent startup")
			}

			publish(old, oldKey)
			server := webhook.NewServer(opts)
			done := make(chan error, 1)
			go func() { done <- server.Start(t.Context()) }()
			t.Cleanup(func() {
				select {
				case err := <-done:
					must(err)
				case <-time.After(5 * time.Second):
					t.Error("webhook did not stop")
				}
			})
			dial := func(config *tls.Config) error {
				conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", addr.String(), config)
				if err != nil {
					return err
				}
				return conn.Close()
			}
			waitTrusted := func(pool *x509.CertPool) {
				t.Helper()
				deadline := time.Now().Add(20 * time.Second)
				for {
					err := dial(&tls.Config{RootCAs: pool, ServerName: tc.host})
					if err == nil {
						return
					}
					if time.Now().After(deadline) {
						t.Fatal(err)
					}
					time.Sleep(time.Second)
				}
			}
			waitTrusted(oldCA)
			must(dial(&tls.Config{RootCAs: both, ServerName: tc.host}))
			var wrongName x509.HostnameError
			if !errors.As(dial(&tls.Config{RootCAs: both, ServerName: "other.example.test"}), &wrongName) {
				t.Fatal("wrong hostname was not rejected")
			}
			var expired x509.CertificateInvalidError
			if !errors.As(dial(&tls.Config{RootCAs: both, ServerName: tc.host, Time: func() time.Time {
				return time.Now().AddDate(2, 0, 0)
			}}), &expired) || expired.Reason != x509.Expired {
				t.Fatal("expired certificate was not rejected")
			}

			publish(next, oldKey)
			// Keep the broken pair across a full controller-runtime polling cycle.
			time.Sleep(11 * time.Second)
			must(dial(&tls.Config{RootCAs: oldCA, ServerName: tc.host}))
			publish(next, nextKey)
			waitTrusted(newCA)
			must(dial(&tls.Config{RootCAs: both, ServerName: tc.host}))
			var untrusted x509.UnknownAuthorityError
			if !errors.As(dial(&tls.Config{RootCAs: oldCA, ServerName: tc.host}), &untrusted) {
				t.Fatal("old CA still trusted new certificate")
			}
		})
	}
}
