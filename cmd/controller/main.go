// Command controller manages one explicitly selected NATGateway.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"external-nat.clemon.icu/controller/internal/controller"
	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

var version = "dev"

func fatal(message string) {
	slog.Error(message)
	os.Exit(1)
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	// Framework errors can contain raw server responses. Only log the
	// controller's normalized diagnostics, never arbitrary API errors.
	ctrl.SetLogger(logr.Discard())
	showVersion := flag.Bool("version", false, "print build version and exit")
	ns := flag.String("namespace", "external-nat-system", "controller namespace")
	dir := flag.String("cert-dir", "", "directory containing webhook tls.crt and tls.key")
	identity := flag.String("controller-user", "", "authenticated controller username")
	var gateway string
	flag.Func("gateway", "exact name of the single managed NATGateway", func(name string) error {
		if gateway != "" || name == "" {
			return errors.New("specify exactly one gateway")
		}
		gateway = name
		return nil
	})
	claims := flag.Bool("claim-access", false, "enable LB Claim access, including pending releases")
	probe := flag.String("health-address", ":8081", "health and readiness address")
	metrics := flag.String("metrics-address", "127.0.0.1:8080", "Prometheus address, 0 to disable")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if *ns == "" || *dir == "" || *identity == "" || gateway == "" || flag.NArg() != 0 {
		fatal("namespace, cert-dir, controller-user and one gateway are required")
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		fatal("Kubernetes configuration unavailable")
	}
	cfg.WarningHandler = rest.NoWarnings{}
	m, err := controller.NewManager(cfg, *ns, *probe, webhook.NewServer(webhook.Options{CertDir: *dir}))
	if err != nil {
		fatal("manager setup failed")
	}
	opts := controller.Options{MetricsAddress: *metrics, Namespace: *ns, Controller: *identity, ClaimAccess: *claims, ManagedGateway: gateway}
	if err := controller.Wire(m, opts); err != nil {
		if diagnostic, ok := err.(controller.StartupError); ok {
			fatal(diagnostic.Error())
		}
		fatal("controller setup failed")
	}
	slog.Info("Controller starting", "version", version, "claimAccess", *claims, "metrics", *metrics != "" && *metrics != "0")
	if err = controller.Run(ctrl.SetupSignalHandler(), m); err != nil {
		fatal("manager stopped with error")
	}
}
