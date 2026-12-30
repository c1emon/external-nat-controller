package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	"external-nat.clemon.icu/controller/internal/mapping"
	auth "k8s.io/api/authentication/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestWireRejectsInvalidStartupBeforeAPIAccess(t *testing.T) {
	for name, edit := range map[string]func(*Options){
		"missing":      func(o *Options) { o.ManagedGateway = "" },
		"wildcard":     func(o *Options) { o.ManagedGateway = "*" },
		"list":         func(o *Options) { o.ManagedGateway = "edge,other" },
		"whitespace":   func(o *Options) { o.ManagedGateway = " edge" },
		"namespace":    func(o *Options) { o.Namespace = "invalid.ns" },
		"missing user": func(o *Options) { o.Controller = "" },
		"anonymous":    func(o *Options) { o.Controller = "system:anonymous" },
		"default SA":   func(o *Options) { o.Controller = "system:serviceaccount:other:default" },
		"default SA with claims": func(o *Options) {
			o.Controller = "system:serviceaccount:system:default"
			o.ClaimAccess = true
		},
		"claim user":       func(o *Options) { o.ClaimAccess = true },
		"private single":   func(o *Options) { o.writeGateway = "edge" },
		"private multiple": func(o *Options) { o.writeGateways = []string{"edge", "other"} },
		"history":          func(o *Options) { o.History = struct{ History }{} },
		"callback":         func(o *Options) { o.OnPlans = func(string, []mapping.Plan) {} },
	} {
		t.Run(name, func(t *testing.T) {
			o := Options{ManagedGateway: "edge", Namespace: "system", Controller: "vm-user"}
			edit(&o)
			if Wire(nil, o) == nil {
				t.Fatal("accepted invalid options")
			}
		})
	}
}

type startupManager struct {
	ctrl.Manager
	c client.Client
}

func (m startupManager) GetClient() client.Client { return m.c }

type startupClient struct {
	client.Client
	user  string
	err   error
	calls int
}

func (c *startupClient) Create(ctx context.Context, obj client.Object, _ ...client.CreateOption) error {
	c.calls++
	if _, ok := ctx.Deadline(); !ok {
		panic("unbounded review")
	}
	obj.(*auth.SelfSubjectReview).Status.UserInfo.Username = c.user
	return c.err
}

func TestStartupIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, configured, actual string
		claims                   bool
		err                      error
		wantOK                   bool
	}{
		{"standalone", "vm-user", "vm-user", false, nil, true},
		{"dedicated in default namespace", "system:serviceaccount:default:default-writer", "system:serviceaccount:default:default-writer", true, nil, true},
		{"claims", policySA, policySA, true, nil, true},
		{"mismatch", "vm-user", "other-user", false, nil, false},
		{"empty response", policySA, "", true, nil, false},
		{"unavailable", policySA, policySA, true, errors.New("private-body"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := Options{ManagedGateway: "edge.example", Namespace: "system", Controller: tc.configured, ClaimAccess: tc.claims}
			c := &startupClient{user: tc.actual, err: tc.err}
			m := startupManager{c: c}
			var err error
			if tc.wantOK {
				err = o.verifyStartup(m)
			} else {
				err = Wire(m, o)
			}
			if (err == nil) != tc.wantOK || c.calls != 1 {
				t.Fatal("unexpected review result or count")
			}
			if err != nil {
				for _, sensitive := range []string{tc.configured, tc.actual, "private-body"} {
					if sensitive != "" && strings.Contains(err.Error(), sensitive) {
						t.Fatal("sensitive startup error")
					}
				}
			}
		})
	}
}
