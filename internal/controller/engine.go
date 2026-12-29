package controller

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/mapping"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type Engine struct {
	admissionGate *admissionGate
	claimSynced   atomic.Bool
	writer        *writer
	serial        sync.Mutex
	closing       sync.Map
	probeFailures sync.Map // gateway name -> last reported failure
	*Store
	Client client.Client
	Risk   func(string) bool
}

// History is empty in C2 except in isolated fixtures. Never infer it from
// public status, device IDs or absence from a single observation.
type History interface {
	Prior(string) []mapping.Prior
	CanReplace(Snapshot) bool
}

type Options struct {
	ManagedGateway string
	ClaimAccess    bool
	// Private selectors are reserved for isolated integration harnesses.
	writeGateway          string
	writeGateways         []string
	Namespace, Controller string
	History               History
	OnPlans               func(string, []mapping.Plan)
}

func Wire(m ctrl.Manager, o Options) error {
	if err := o.verifyStartup(m); err != nil {
		return err
	}
	e := &Engine{Store: &Store{Reader: m.GetAPIReader(), Writer: m.GetClient(), Namespace: o.Namespace, Controller: o.Controller, ClaimAccess: o.ClaimAccess}, Client: m.GetClient()}
	if o.History != nil {
		e.Risk = func(n string) bool { return len(o.History.Prior(n)) > 0 }
	} else {
		e.writer = &writer{Store: e.Store}
		if err := m.Add(e.writer); err != nil {
			return err
		}
	}
	w := m.GetWebhookServer()

	w.Register("/validate", &admission.Webhook{Handler: check.Hook{
		ManagedGateway: o.ManagedGateway,
		Reader:         e.Reader, Capacity: e.capacity, Controller: o.Controller, Protect: e.protectAdmission,
		Policy: func(ctx context.Context) *mapping.Policy { return e.Read(ctx).Policy },
	}})
	e.admissionGate = &admissionGate{tls: w.StartedChecker(), route: func(ctx context.Context) error {
		return probeAdmission(ctx, e.Client, o.Namespace)
	}}
	return setup(m, o.Namespace, nil, e, func(ctx context.Context, b Batch) (time.Duration, error) {
		if e.writer != nil && !e.writer.accepting() {
			return time.Second, nil
		}
		return schedule(e.process(ctx, b, o))
	})
}

var errChanged = errors.New("dependencies changed")

// Keep API response bodies out of the controller log. An error asks
// controller-runtime to back off and must never carry RequeueAfter.
func schedule(after time.Duration, err error) (time.Duration, error) {
	switch {
	case err == nil:
		return after, nil
	case errors.Is(err, errGatewaySelection):
		return 0, errGatewaySelection
	case errors.Is(err, errChanged), apierrors.IsConflict(err):
		return time.Second, nil
	case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
		return 0, errors.New("Kubernetes access denied")
	case errors.Is(err, errSync):
		return 0, errors.New("cannot verify controller state")
	default:
		return 0, errors.New("controller operation failed")
	}
}
