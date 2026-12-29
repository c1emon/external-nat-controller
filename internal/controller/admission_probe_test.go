package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	v1 "k8s.io/api/admission/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type probeWriter struct {
	client.Writer
	t     *testing.T
	reply func(meta.Status) error
}

func (w probeWriter) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	options := new(client.CreateOptions).ApplyOptions(opts)
	raw, err := json.Marshal(obj)
	if err != nil || !check.Valid(raw, "NATMapping") || obj.GetNamespace() != "local" ||
		len(options.DryRun) != 1 || options.DryRun[0] != meta.DryRunAll {
		w.t.Fatal("probe is not a valid local dry-run")
	}
	var req admission.Request
	req.Kind.Kind = "NATMapping"
	req.Name = obj.GetName()
	req.Operation = v1.Create
	req.Object.Raw = raw
	req.DryRun = new(true)
	resp := (check.Hook{}).Handle(ctx, req)
	if resp.Allowed || resp.Result == nil || resp.Result.Details == nil {
		w.t.Fatal("expected structured denial")
	}
	return w.reply(*resp.Result)
}

func TestProbeAdmission(t *testing.T) {
	denied := func(s meta.Status) error { return &apierrors.StatusError{ErrStatus: s} }
	for _, tt := range []struct {
		name  string
		reply func(meta.Status) error
		want  error
	}{
		{"localized", func(s meta.Status) error { s.Message = "拒绝"; return denied(s) }, nil},
		{"unregistered", func(meta.Status) error { return nil }, errRouteMissing},
		{"timeout", func(meta.Status) error { return context.DeadlineExceeded }, errRouteFailed},
		{"same text", func(s meta.Status) error { s.Details = nil; return denied(s) }, errRouteFailed},
		{"stale", func(s meta.Status) error { s.Details.Name = "older"; return denied(s) }, errRouteFailed},
		{"other denial", func(s meta.Status) error {
			s.Details.Causes[0].Type = meta.CauseTypeFieldValueInvalid
			return denied(s)
		}, errRouteFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := probeAdmission(t.Context(), probeWriter{t: t, reply: tt.reply}, "local"); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestAdmissionGate(t *testing.T) {
	var tlsErr, routeErr error
	e := &Engine{admissionGate: &admissionGate{
		tls:   func(*http.Request) error { return tlsErr },
		route: func(context.Context) error { return routeErr },
	}}
	run := func(want string, retry time.Duration, loseBeforeWrite bool) {
		t.Helper()
		got := "blocked"
		result, err := processReady(t.Context(), e, Batch{Gateway: &api.NATGateway{}}, func(ctx context.Context, b Batch) (time.Duration, error) {
			got = "normal"
			if b.CleanupOnly {
				got = "cleanup"
			}
			if loseBeforeWrite {
				routeErr = errRouteFailed
				if e.admissionAllowed(ctx) {
					t.Fatal("stale write permission")
				}
			}
			return 0, nil
		})
		if err != nil || got != want || result.RequeueAfter != retry {
			t.Fatalf("got %s %v %v, want %s %v", got, result, err, want, retry)
		}
	}
	tlsErr = errSync
	run("blocked", time.Second, false)
	tlsErr, routeErr = nil, errRouteMissing
	run("blocked", time.Second, false)
	routeErr = nil
	e.writer = &writer{}
	run("blocked", time.Second, false)
	if !e.admissionGate.confirmed.Load() {
		t.Fatal("standby did not establish initial admission confirmation")
	}
	before := e.admissionGate.failures.Load()
	routeErr = errRouteMissing
	run("blocked", time.Second, false)
	if e.admissionGate.failures.Load() != before {
		t.Fatal("confirmed standby repeated the admission probe")
	}
	e.writer.ctx = t.Context()
	run("cleanup", 5*time.Second, false)
	e.writer = nil
	routeErr = nil
	run("normal", 5*time.Minute, false)
	run("normal", time.Second, true)
	run("cleanup", 5*time.Second, false)
	tlsErr, routeErr = errSync, nil
	run("cleanup", 5*time.Second, false)
	tlsErr = nil
	run("normal", 5*time.Minute, false)
}
