package admission

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	m "external-nat.clemon.icu/controller/internal/mapping"
	"k8s.io/apimachinery/pkg/util/intstr"
	"net/netip"
	"testing"
)

func TestRules(t *testing.T) {
	p := m.ParsePolicy("defaultFamilies: [IPv4]\ncrossNamespaceRefs:\n- from: [dev]\n  to: [test]\n- from: [prod]\n  to: [other]")
	if p == nil || !p.Reference("dev", "test") || p.Reference("dev", "other") {
		t.Fatal("cross rule")
	}
	r := api.Policy{AllowedNamespaces: []api.Name{"dev"}, AllowedExternalIPGroups: []string{"*"}, AllowedModes: []string{"DNAT"}, AllowedProtocols: []string{"TCP"}, AllowedVIPCIDRs: []api.Name{"192.0.2.0/24"}, AllowedServicePorts: []intstr.IntOrString{intstr.FromInt(443)}, AllowedExternalPorts: []intstr.IntOrString{intstr.FromString("8000-9000")}}
	a := m.Access{Namespace: "dev", Group: "public", Protocol: "TCP", Mode: "DNAT", Service: 443, External: 8443}
	if a.Match([]api.Policy{r}) != m.Possible {
		t.Fatal("missing VIP")
	}
	a.VIP = netip.MustParseAddr("192.0.2.1")
	if a.Match([]api.Policy{r}) != m.Allowed {
		t.Fatal("allow")
	}
	b := r
	b.AllowedNamespaces = nil
	r.AllowedProtocols = nil
	if a.Match([]api.Policy{r, b}) != m.Excluded {
		t.Fatal("mixed rule")
	}
	for _, s := range []string{"0", "-1", "1.5", "65536", "3-1", "1,,2"} {
		if _, _, ok := m.Ports(s); ok {
			t.Fatal(s)
		}
	}
	if n, _, ok := m.Ports("1-65535,443"); !ok || n != 65536 {
		t.Fatal("range")
	}
}
func TestInvalidPolicy(t *testing.T) {
	for _, suffix := range []string{"crossNamespaceRefs: null", "---\ndefaultFamilies: [IPv6]", "bad: true"} {
		if m.ParsePolicy("defaultFamilies: [IPv4]\n"+suffix) != nil {
			t.Fatal(suffix)
		}
	}
	if Valid([]byte(`{"spec":{"gateway":"edge","serviceRef":{"name":"app"},"mappings":[{"name":"x"},{"name":"x"}]}}`), "NATMapping") {
		t.Fatal("duplicate")
	}
}
