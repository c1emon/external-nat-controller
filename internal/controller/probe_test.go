package controller

import (
	"bytes"
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/intstr"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestIncidentDuringProbe(t *testing.T) {
	d := gatewaytest.New()
	cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "status") {
			d.Incident("late", false)
		}
		d.ServeHTTP(w, r)
	}))
	cl, err := g.New(cfg, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	f := probe(t.Context(), cl, nil)
	gw := new(api.NATGateway)
	captureIncidents(gw, f)
	if !f.InvalidatedRead || !gw.Status.Paused {
		t.Fatal("lost incident on revision change")
	}
}
func TestProbe(t *testing.T) {
	for _, tc := range []struct{ old, new, reason string }{
		{`"platformVersion":"test"`, `"platformVersion":"26.8"`, ""},
		{"Full", "Full", ""}, {"Full", "Unsupported", "Unsupported"}, {"Full", "CleanupOnly", "CleanupOnly"}, {`"Read","Write"`, `"Read"`, "PermissionDenied"}, {`"TCP"`, `"UDP"`, ""}, {`"revision":"10"`, `"revision":null`, "GatewayUnknown"}, {`"state":"Ready"`, `"state":"Unknown"`, "GatewayUnknown"}, {"batch", "409", "GatewayUnknown"}, {"batch", "missing", ""}, {"batch", "allow", ""},
	} {
		t.Run(tc.new, func(t *testing.T) {
			d := gatewaytest.New()
			n := 0
			cfg, auth := gatewaytest.TLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				d.ServeHTTP(rec, r)
				body := rec.Body.Bytes()
				if tc.old == "batch" {
					body = bytes.ReplaceAll(body, []byte(`"maxBatch":64`), []byte(`"maxBatch":1`))
					if strings.HasSuffix(r.URL.Path, "check") {
						n++
						if n == 2 {
							switch tc.new {
							case "409":
								w.WriteHeader(409)
								return
							case "missing":
								body = []byte(`{"apiVersion":"v1","revision":"10","results":[]}`)
							}
						}
					}
				} else {
					body = bytes.ReplaceAll(body, []byte(tc.old), []byte(tc.new))
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(rec.Code)
				_, _ = w.Write(body)
			}))
			c, e := g.New(cfg, auth)
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			req := candidates()
			f := probe(context.Background(), c, req)
			if tc.new == `"platformVersion":"26.8"` && (f.Capabilities.PlatformVersion != "26.8" || !slices.Contains(d.Calls(), "check")) {
				t.Fatal("unlisted platform must preserve the reported version and check eligible mappings")
			}
			if tc.new == `"UDP"` && (len(f.Decisions) != 0 || slices.Contains(d.Calls(), "check")) {
				t.Fatal("TCP was checked without a TCP profile")
			}
			if tc.new == "missing" && (f.Additional == nil || len(f.Decisions) != 2) {
				t.Fatal("partial check lost observation")
			}
			if f.Reason != tc.reason || tc.new == "Unsupported" && len(d.Calls()) != 1 {
				t.Fatal(f.Reason, d.Calls())
			}
			if tc.old == "batch" || tc.new == "Full" {
				_, why := req[0].Choices[0].Select(f.Decisions)
				want := "AmbiguousVIP"
				if tc.new == "409" || tc.new == "missing" {
					want = "Unknown"
				}
				if why != want || tc.new == "409" && len(f.Decisions) != 0 {
					t.Fatal(why)
				}
			}
		})
	}
}

func TestProbeMixedProtocols(t *testing.T) {
	for _, protocols := range [][]string{{}, {"TCP"}, {"UDP"}, {"TCP", "UDP"}} {
		t.Run(strings.Join(protocols, "+"), func(t *testing.T) {
			cycle, r, _ := existingMapping()
			r.Gateway.Spec.Policies[0].AllowedProtocols = []string{"TCP", "UDP"}
			r.Service.Spec.Ports = append(r.Service.Spec.Ports, core.ServicePort{Port: 443, Protocol: "UDP"})
			port := intstr.FromInt(443)
			r.App.Spec.Mappings[0].ServicePorts = &port
			r.Resolve()
			d := gatewaytest.NewWithProtocols(protocols...)
			cfg, auth := gatewaytest.TLS(t, d)
			cl, err := g.New(cfg, auth)
			if err != nil {
				t.Fatal(err)
			}
			defer cl.Close()
			in := mapping.Input{Current: true, Gateway: r.Gateway, Requests: []mapping.Request{r}}
			in.Facts = probe(t.Context(), cl, in.Requests)
			if in.Facts.Reason != "" || len(in.Facts.Decisions) != len(protocols) {
				t.Fatal("profile leaked into checks", in.Facts.Reason, len(in.Facts.Decisions))
			}
			plans := in.Plans()
			s := cycle.results(t.Context(), r, plans, nil, in.Facts, true)
			if len(s.Decisions) != 2 {
				t.Fatal("missing protocol decisions")
			}
			for i, protocol := range []string{"TCP", "UDP"} {
				p, d := plans[i], s.Decisions[i]
				if d.Protocol != protocol {
					t.Fatal("ambiguous protocol result")
				}
				if slices.Contains(protocols, protocol) {
					if p.Action != mapping.Add || p.Mapping.Protocol != protocol {
						t.Fatal("supported profile blocked", p.Reason)
					}
				} else if p.Action != mapping.Wait || p.Selected || d.Reason != "UnsupportedProfile" || d.Eligible != "False" {
					t.Fatal("unsupported profile", d)
				}
			}
		})
	}
}

func TestManagement(t *testing.T) {
	gw := &api.NATGateway{}
	identity(gw)
	gw.Status.ConfirmedBy = "a"
	no, yes := false, true
	p := g.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no}
	f := mapping.Facts{Reason: "GatewayUnknown", Failed: true, Capabilities: g.Capabilities{Compatibility: "Full", Permissions: []string{"Read", "Write"}}, Status: g.Status{Health: "Ready", Protection: p}, Observation: g.Observation{Protection: p}}
	management(gw, f)
	if meta.IsStatusConditionTrue(gw.Status.Conditions, "Ready") {
		t.Fatal("failed request")
	}
	f.Observation.Protection.EmergencyDisabled = &yes
	management(gw, f)
	if !meta.IsStatusConditionFalse(gw.Status.Conditions, "Ready") {
		t.Fatal("emergency")
	}
}
func TestFrozenAndRetiring(t *testing.T) {
	a := api.ExternalIPGroup{Name: "a", Family: "IPv4", Default: true}
	b := api.ExternalIPGroup{Name: "b", Family: "IPv4"}
	gw := api.NATGateway{Spec: api.NATGatewaySpec{ExternalIPGroups: []api.ExternalIPGroup{a, b}}, Status: api.NATGatewayStatus{Frozen: []string{"b"}}}
	if !frozenChange(gw, api.NATGatewaySpec{ExternalIPGroups: []api.ExternalIPGroup{b}}) || frozenChange(gw, gw.Spec) {
		t.Fatal("implicit default")
	}
	a.Default = false
	b.Default = true
	if !frozenChange(gw, api.NATGatewaySpec{ExternalIPGroups: []api.ExternalIPGroup{a, b}}) {
		t.Fatal("explicit switch")
	}
	yes := true
	f := mapping.Facts{}
	f.Observation.Protection.Retiring = &yes
	management(&gw, f)
	management(&gw, mapping.Facts{Reason: "GatewayUnknown"})
	if !gw.Status.DeviceRetiring || !locked(gw.Status) {
		t.Fatal("device retirement")
	}
}
