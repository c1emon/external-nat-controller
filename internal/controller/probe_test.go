package controller

import (
	"bytes"
	"context"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/api/meta"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func candidates() []mapping.Request {
	var c mapping.Choice
	for _, vip := range []string{"192.0.2.1", "192.0.2.2"} {
		m, _ := mapping.Identify(mapping.Owner{MappingUID: "x", GatewayUID: "g", ServiceUID: "s", GroupID: "1"}, g.Mapping{TargetAddress: vip, TargetPort: 443, ExternalPort: 8443, Interface: "wan", Protocol: "TCP", AddressType: "Static", Family: "IPv4", Mode: "DNAT", ExternalAddress: "203.0.113.10"})
		c.Options = append(c.Options, mapping.Candidate{Mapping: m, Reservation: "Cooperative"})
	}
	return []mapping.Request{{Choices: []mapping.Choice{c}}}
}
func TestProbe(t *testing.T) {
	for _, tc := range []struct{ old, new, reason string }{
		{"Full", "Full", ""}, {"Full", "Unsupported", "Unsupported"}, {"Full", "CleanupOnly", "CleanupOnly"}, {`"Read","Write"`, `"Read"`, "PermissionDenied"}, {`"TCP"`, `"UDP"`, "UnsupportedProfile"}, {`"revision":"10"`, `"revision":null`, "GatewayUnknown"}, {`"state":"Ready"`, `"state":"Unknown"`, "GatewayUnknown"}, {"batch", "409", "GatewayUnknown"}, {"batch", "missing", ""}, {"batch", "allow", ""},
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
