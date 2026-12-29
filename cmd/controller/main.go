// Command controller manages one explicitly selected NATGateway.
package main

import (
	"errors"
	"flag"
	"log"

	"external-nat.clemon.icu/controller/internal/controller"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

func main() {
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
	probe := flag.String("health-address", ":8081", "readiness address")
	flag.Parse()
	if *ns == "" || *dir == "" || *identity == "" || gateway == "" || flag.NArg() != 0 {
		log.Fatal("namespace, cert-dir, controller-user and one gateway are required")
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		log.Fatal("Kubernetes configuration unavailable")
	}
	m, err := controller.NewManager(cfg, *ns, *probe, webhook.NewServer(webhook.Options{CertDir: *dir}))
	if err != nil {
		log.Fatal("manager setup failed")
	}
	opts := controller.Options{Namespace: *ns, Controller: *identity, ClaimAccess: *claims, ManagedGateway: gateway}
	if err := controller.Wire(m, opts); err != nil {
		if diagnostic, ok := err.(controller.StartupError); ok {
			log.Fatal(diagnostic)
		}
		log.Fatal("controller setup failed")
	}
	if err = controller.Run(ctrl.SetupSignalHandler(), m); err != nil {
		log.Fatal("manager stopped with error")
	}
}
