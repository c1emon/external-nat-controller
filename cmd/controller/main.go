// Command controller runs the single-instance C2 decision loop.
package main

import (
	"external-nat.clemon.icu/controller/internal/controller"
	"flag"
	"log"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

func main() {
	ns := flag.String("namespace", "external-nat-system", "controller namespace")
	dir := flag.String("cert-dir", "", "directory containing webhook tls.crt and tls.key")
	identity := flag.String("controller-user", "", "authenticated controller username")
	claims := flag.Bool("claim-access", false, "enable LB Claim access, including pending releases")
	probe := flag.String("health-address", ":8081", "readiness address")
	flag.Parse()
	if *ns == "" || *dir == "" {
		log.Fatal("namespace and cert-dir are required")
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		log.Fatal("Kubernetes configuration unavailable")
	}
	m, err := controller.NewManager(cfg, *ns, *probe, webhook.NewServer(webhook.Options{CertDir: *dir}))
	if err != nil || controller.Wire(m, controller.Options{Namespace: *ns, Controller: *identity, ClaimAccess: *claims}) != nil {
		log.Fatal("manager setup failed")
	}
	if err = m.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Fatal("manager stopped with error")
	}
}
