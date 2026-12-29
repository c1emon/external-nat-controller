package controller

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

var (
	errRouteMissing = errors.New("admission probe unexpectedly accepted")
	errRouteFailed  = errors.New("cannot verify admission rejection")
)

// Exercise a real, protected finalizer on a schema-valid Mapping. The random
// name binds the structured denial to this request, including across replicas.
func probeAdmission(ctx context.Context, c client.Writer, ns string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	port := intstr.FromInt(8443)
	name := "validation-probe-" + string(uuid.NewUUID())
	probe := &api.NATMapping{
		ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: name, Finalizers: []string{finalizer}},
		Spec:       api.NATMappingSpec{Gateway: "probe", ServiceRef: api.ServiceReference{Name: "probe"}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}},
	}
	err := c.Create(ctx, probe, client.DryRunAll)
	if err == nil {
		return errRouteMissing
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return errRouteFailed
	}
	s := status.Status()
	if s.Code != http.StatusForbidden || s.Reason != meta.StatusReasonForbidden || s.Details == nil || s.Details.Name != name || len(s.Details.Causes) != 1 || s.Details.Causes[0].Type != check.ProtectedFinalizer {
		return errRouteFailed
	}
	return nil
}

type admissionGate struct {
	tls       healthz.Checker
	route     func(context.Context) error
	confirmed atomic.Bool
	failures  atomic.Uint64
}

func (e *Engine) admissionAllowed(ctx context.Context) bool {
	g := e.admissionGate
	if g == nil {
		return true
	}
	if g.tls(nil) != nil || g.route(ctx) != nil || ctx.Err() != nil {
		g.failures.Add(1)
		return false
	}
	g.confirmed.Store(true)
	return true
}
