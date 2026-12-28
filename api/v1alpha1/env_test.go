//go:build integration

package v1alpha1

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

type object = map[string]any

func TestLocalAPI(t *testing.T) {
	local := false
	env := &envtest.Environment{UseExistingCluster: &local, CRDDirectoryPaths: []string{"../../charts/external-nat-controller/crds"}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	c, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const gateway = `"provider":"OPNsense","host":"gw.example","credentialsRef":"api","interface":"wan",`
	const mapping = `"gateway":"edge","serviceRef":{"name":"web"},"mappings":`
	const cleanup = `"gateway":"edge","action":"ConfirmMappingCleanup","mappingRef":{"name":"x","namespace":"default","uid":"1"},"entries":`
	for _, tc := range []struct {
		kind, spec       string
		invalid, updates []string
	}{
		{"NATMapping", mapping + `[{"ips":null,"protocols":null,"servicePorts":null,"externalPorts":null,"externalIPGroupRefs":{"ipv4":null,"ipv6":null,"extra":1},"other":true}],"extra":true`,
			[]string{mapping + "[]", mapping + `[{"name":"-bad"}]`, mapping + `[{"ips":["192.0.2.1"],"families":["IPv4"]}]`, mapping + `[{"protocols":["SCTP"]}]`, mapping + `[{"externalIPGroupRefs":{"ipv6":"*"}}]`, mapping + `[{"ips":[]}]`},
			[]string{`{"gateway":"other"}`, `{"serviceRef":{"name":"x"}}`}},
		{"NATGateway", gateway + `"externalIPGroups":[{"name":"v4","family":"IPv4","addresses":["192.0.2.1"],"extra":true}],"policies":[{"allowedExternalIPGroups":["*"],"other":"x"}]`,
			[]string{gateway + `"port":65536`, gateway + `"externalIPGroups":[{"name":"bad.name","family":"IPv4","mode":"Dynamic"}]`, gateway + `"policies":[{"allowedExternalIPGroups":["Bad"]}]`}, nil},
		{"NATGatewayAction", `"gateway":"edge","action":"Freeze","group":null,"confirmationID":"x"`,
			[]string{`"gateway":"edge","action":"Freeze","firewall":null,"confirmationID":"x"`, `"gateway":"edge","action":"Freeze","confirmationID":"` + strings.Repeat("号", 43) + `"`, cleanup + `[{"entryID":"a","incidentID":"i"},{"entryID":"a","incidentID":"j"}]`, `"gateway":"edge","action":"Freeze","group":"*","confirmationID":"x"`, `"gateway":"edge","action":"Resume","confirmationID":"x"`}, []string{`{"confirmationID":"y"}`}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			for _, suffix := range []string{"", "List"} {
				if _, err := scheme.New(GroupVersion.WithKind(tc.kind + suffix)); err != nil {
					t.Fatal(err)
				}
			}
			r := c.Resource(GroupVersion.WithResource(strings.ToLower(tc.kind) + "s"))
			var api dynamic.ResourceInterface = r
			if tc.kind == "NATMapping" {
				api = r.Namespace("default")
			}
			create := func(spec, name string) (*unstructured.Unstructured, error) {
				u := &unstructured.Unstructured{}
				u.SetGroupVersionKind(GroupVersion.WithKind(tc.kind))
				u.SetName(name)
				var fields object
				if err := json.Unmarshal([]byte("{"+spec+"}"), &fields); err != nil {
					t.Fatal(err)
				}
				u.Object["spec"] = fields
				u.Object["status"] = object{"observedGeneration": int64(9)}
				return api.Create(ctx, u, metav1.CreateOptions{FieldValidation: "Ignore"})
			}
			u, err := create(tc.spec, "good")
			if err != nil {
				t.Fatal(err)
			}
			assertSpec := func(u *unstructured.Unstructured, s string) {
				t.Helper()
				var want, got object
				b, _ := json.Marshal(u.Object["spec"])
				if json.Unmarshal([]byte("{"+s+"}"), &want) != nil || json.Unmarshal(b, &got) != nil || !reflect.DeepEqual(want, got) {
					t.Fatalf("spec changed: %s", b)
				}
			}
			assertSpec(u, tc.spec)
			if u.Object["status"] != nil {
				t.Fatal("created status")
			}
			u.Object["status"] = object{"observedGeneration": int64(1)}
			u, err = api.UpdateStatus(ctx, u, metav1.UpdateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			u.SetLabels(map[string]string{"test": "true"})
			delete(u.Object, "status")
			u, err = api.Update(ctx, u, metav1.UpdateOptions{FieldValidation: "Ignore"})
			if err != nil {
				t.Fatal(err)
			}
			assertSpec(u, tc.spec)
			if n, _, _ := unstructured.NestedInt64(u.Object, "status", "observedGeneration"); n != 1 {
				t.Fatal("overwrote status")
			}
			for _, bad := range tc.invalid {
				if _, err := create(bad, "bad"); !apierrors.IsInvalid(err) {
					t.Errorf("expected invalid %s: %v", bad, err)
				}
			}
			for _, bad := range tc.updates {
				if _, err := api.Patch(ctx, "good", types.MergePatchType, []byte(`{"spec":`+bad+"}"), metav1.PatchOptions{}); !apierrors.IsInvalid(err) {
					t.Errorf("expected immutable %s: %v", bad, err)
				}
			}
			switch tc.kind {
			case "NATGateway":
				spec := gateway + `"externalIPGroups":[{"name":"wan-v6","family":"IPv6","mode":"Dynamic","interface":"wan6"}]`
				dynamicGroup, err := create(spec, "dynamic")
				if err != nil {
					t.Fatal(err)
				}
				assertSpec(dynamicGroup, spec)
			case "NATGatewayAction":
				for name, spec := range map[string]string{
					"cleanup":  cleanup + `[{"entryID":"a","incidentID":"i"},{"entryID":"b","incidentID":"j"}]`,
					"freeze":   `"gateway":"edge","action":"Freeze","group":"public-v4","confirmationID":"x"`,
					"unfreeze": `"gateway":"edge","action":"Unfreeze","firewall":true,"confirmationID":"y"`,
				} {
					action, err := create(spec, name)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					assertSpec(action, spec)
				}
			case "NATMapping":
				t.Run("mapping status", func(t *testing.T) {
					app, err := create(mapping+"[{},{}]", "mapping-status")
					if err != nil {
						t.Fatal(err)
					}
					testMappingStatus(t, api, app)
				})
				for _, fields := range []string{`{"families":null,"externalIPGroupRefs":null}`, `{}`} {
					u, err = api.Patch(ctx, "good", types.JSONPatchType, []byte(`[{"op":"replace","path":"/spec/mappings/0","value":`+fields+`}]`), metav1.PatchOptions{})
					if err != nil {
						t.Fatal(err)
					}
					assertSpec(u, mapping+"["+fields+"]"+`,"extra":true`)
				}
			}
		})
	}
}

func testMappingStatus(t *testing.T, api dynamic.ResourceInterface, u *unstructured.Unstructured) {
	ctx := t.Context()
	dnat := MappingResult{Index: 0, Group: "public-v4", Family: "IPv4", Mode: "DNAT", Protocol: "TCP",
		ExternalPort: 8443, TargetAddress: "10.0.0.2", TargetPort: 443, MappingID: "old", MappingVersion: "2",
		Eligible: "True", ConfigSynced: "True", Reason: "Ready"}
	direct := MappingResult{Index: 1, Family: "IPv6", Mode: "Firewall", Protocol: "UDP",
		ExternalPort: 443, TargetAddress: "2600::1", TargetPort: 443, MappingID: "new", MappingVersion: "3",
		Eligible: "True", ConfigSynced: "True", Reason: "Ready"}
	for _, results := range [][]MappingResult{{dnat}, {dnat, direct}} {
		status := NATMappingStatus{ObservedGeneration: 1, Mappings: results}
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&status)
		if err != nil {
			t.Fatal(err)
		}
		u.Object["status"] = raw
		if _, err := api.UpdateStatus(ctx, u, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		u, err = api.Get(ctx, u.GetName(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(u.Object["status"], raw) {
			t.Fatalf("status changed: %v", u.Object["status"])
		}
	}
	for _, patch := range []string{
		`{"op":"remove","path":"/status/mappings/0/group"}`,
		`{"op":"replace","path":"/status/mappings/0/group","value":""}`,
		`{"op":"add","path":"/status/mappings/1/group","value":"public-v6"}`,
	} {
		if _, err := api.Patch(ctx, u.GetName(), types.JSONPatchType, []byte("["+patch+"]"), metav1.PatchOptions{}, "status"); !apierrors.IsInvalid(err) {
			t.Errorf("expected invalid patch %s: %v", patch, err)
		}
	}
}
