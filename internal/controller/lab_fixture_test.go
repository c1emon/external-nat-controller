//go:build integration && (m2 || m4a1 || m4a2)

package controller

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const wan = "10.40.0.2"

type labFixture struct {
	*testing.T
	ctx    context.Context
	k      client.Client
	device *gateway.Client
	reads  labReadPolicy
}

func labFile(t *testing.T, dir, name string) []byte {
	path := dir + name
	s, err := os.Lstat(path)
	must(t, err)
	if !s.Mode().IsRegular() || s.Mode().Perm() != 0600 {
		t.Fatal("unsafe lab file", name)
	}
	data, err := os.ReadFile(path)
	must(t, err)
	return data
}

func (l *labFixture) connectDevice(dir string, b gateway.Binding) (gateway.Config, gateway.Credentials) {
	user, pass, ok := strings.Cut(string(labFile(l.T, dir, "api")), ":")
	if !ok || strings.ContainsAny(user+pass, "\r\n") {
		l.Fatal("invalid lab credential file")
	}
	cfg := gateway.Config{Binding: b, CAPEM: labFile(l.T, dir, "ca.crt"), ReadTimeout: 20 * time.Second}
	cred := gateway.Credentials{Binding: b, Type: string(core.SecretTypeBasicAuth), Username: user, Password: pass}
	dev, err := gateway.New(cfg, cred)
	must(l.T, err)
	l.device = dev
	l.Cleanup(dev.Close)
	return cfg, cred
}

func labObject(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "default"}
}
func (l *labFixture) create(o client.Object) {
	l.Helper()
	must(l.T, l.k.Create(l.ctx, o))
}
func (l *labFixture) wait(label string, ok func() bool) {
	l.Helper()
	for end := time.Now().Add(100 * time.Second); time.Now().Before(end); {
		if ok() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	l.Fatal(label)
}

func (l *labFixture) record(app *api.NATMapping) *record {
	l.Helper()
	var s core.Secret
	must(l.T, l.k.Get(l.ctx, client.ObjectKey{Namespace: "default", Name: prefix + string(app.UID)}, &s))
	r, err := decode(&s)
	must(l.T, err)
	return r
}

func (l *labFixture) gone(o client.Object) {
	l.Helper()
	key := client.ObjectKeyFromObject(o)
	l.wait("deletion of "+key.Name, func() bool {
		err := l.k.Get(l.ctx, key, o)
		if apierrors.IsNotFound(err) {
			return true
		}
		must(l.T, err)
		return false
	})
}

func (l *labFixture) empty() string {
	l.Helper()
	s, err := readLab(l.ctx, l, l.device.Status)
	must(l.T, err)
	v, err := l.observe(l.ctx)
	must(l.T, err)
	if !clearView(v) || !gatewayProtectionActive(v.Protection) || len(v.Mappings) != 0 || s.Health != "Ready" || !gatewayProtectionActive(s.Protection) || s.Usage.Mappings == nil || *s.Usage.Mappings != 0 || s.Usage.Endpoints == nil || *s.Usage.Endpoints != 0 || s.Revision == nil || v.Revision == nil || *s.Revision != *v.Revision {
		l.Fatal("expected healthy empty device")
	}
	l.Log("empty device at revision", *s.Revision)
	return *s.Revision
}

func (l *labFixture) confirm(g *api.NATGateway) {
	l.create(g)
	key := client.ObjectKeyFromObject(g)
	condition := func(name string) bool { return meta.IsStatusConditionTrue(g.Status.Conditions, name) }
	l.wait("unconfirmed gateway", func() bool {
		must(l.T, l.k.Get(l.ctx, key, g))
		return hasNATFinalizer(g) && g.Status.ConfirmationID != "" && condition("Connected") && condition("Compatible") && condition("PermissionsValid")
	})
	if g.Status.GatewayUID != string(g.UID) || g.Status.Connection != connection(g.Spec) || g.Status.ConfirmedBy != "" || condition("AccessConfirmed") || condition("Ready") {
		l.Fatal("unexpected gateway identity or authorization")
	}
	l.empty()
	a := &api.NATGatewayAction{ObjectMeta: metav1.ObjectMeta{Name: "confirm"}, Spec: api.NATGatewayActionSpec{Gateway: "edge", Action: "ConfirmCapabilities", ConfirmationID: api.ActionID(g.Status.ConfirmationID)}}
	l.create(a)
	l.wait("confirmed gateway", func() bool {
		must(l.T, l.k.Get(l.ctx, key, g))
		return g.Status.ConfirmedBy == string(a.UID) && condition("AccessConfirmed") && condition("Ready")
	})
	l.Log("gateway identity and confirmation passed")
}

func (l *labFixture) observe(ctx context.Context) (gateway.Observation, error) {
	return readLab(ctx, l, l.device.Observe)
}

type labReadPolicy string

const (
	m2Reads labReadPolicy = "M2"
	m4Reads labReadPolicy = "M4"
)

// Only independent Status and Observe calls may retry. A partial 200 is
// returned immediately for the stage's evidence checks, never polled away.
func readLab[T gateway.Status | gateway.Observation](ctx context.Context, l *labFixture, read func(context.Context) (T, error)) (T, error) {
	l.Helper()
	var zero T
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		result, err := read(ctx)
		h, ok := err.(*gateway.HTTPError)
		if !ok || h.Status != 503 {
			return result, err
		}
		delay := time.Second
		switch l.reads {
		case m2Reads:
			if i >= 2 {
				return result, err
			}
		case m4Reads:
			if h.Code != "EvidenceIncomplete" || i >= 3 {
				return result, err
			}
			delay <<= i
		default:
			return result, err
		}
		delay = max(delay, time.Until(h.Retry.All))
		if delay > 10*time.Second {
			return result, err
		}
		l.Log(l.reads, "independent read 503, retry after", delay)
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(delay):
		}
	}
}
