package controller

import (
	"context"
	"strings"
	"time"

	"external-nat.clemon.icu/controller/internal/claim"

	auth "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
)

// StartupError contains only static configuration or identity diagnostics.
type StartupError string

func (e StartupError) Error() string { return string(e) }

// Verify the manager's own credentials before registering any runnable or
// granting the configured username special treatment in admission.
func (o Options) verifyStartup(m ctrl.Manager) error {
	if o.ManagedGateway == "" && (o.History != nil || o.writeGateway != "" || len(o.writeGateways) != 0) {
		return nil
	}
	if o.History != nil || o.OnPlans != nil || o.writeGateway != "" || o.writeGateways != nil {
		return StartupError("managed gateway cannot be combined with test options")
	}
	if len(validation.IsDNS1123Subdomain(o.ManagedGateway)) != 0 || len(validation.IsDNS1123Label(o.Namespace)) != 0 {
		return StartupError("invalid managed gateway or controller namespace")
	}
	if o.Controller == "" || strings.TrimSpace(o.Controller) != o.Controller || o.Controller == "system:anonymous" ||
		o.ClaimAccess && !claim.ValidRequester(o.Controller) {
		return StartupError("invalid controller username (Claim access requires a ServiceAccount)")
	}
	if strings.HasSuffix(o.Controller, ":default") && claim.ValidRequester(o.Controller) {
		return StartupError("controller requires a dedicated ServiceAccount, not default")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var review auth.SelfSubjectReview
	if err := m.GetClient().Create(ctx, &review); err != nil {
		return StartupError("controller SelfSubjectReview unavailable")
	}
	if review.Status.UserInfo.Username != o.Controller {
		return StartupError("authenticated controller identity mismatch")
	}
	return nil
}
