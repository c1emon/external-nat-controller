package mapping

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"fmt"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"testing"
)

func fixture() Request {
	all := []intstr.IntOrString{intstr.FromString("*")}
	port := intstr.FromInt(8443)
	p := ParsePolicy("defaultFamilies: [IPv4]\nvipReservation: {default: Cooperative}")
	return Request{Policy: p, App: &api.NATMapping{ObjectMeta: meta.ObjectMeta{Namespace: "default", UID: "a"}, Spec: api.NATMappingSpec{Mappings: []api.MappingGroup{{ExternalPorts: &port}}}},
		Gateway: &api.NATGateway{ObjectMeta: meta.ObjectMeta{UID: "g"}, Spec: api.NATGatewaySpec{Interface: "wan", Policies: []api.Policy{{AllowedNamespaces: []api.Name{"default"}, AllowedProtocols: []string{"TCP"}, AllowedModes: []string{"DNAT"}, AllowedVIPCIDRs: []api.Name{"*"}, AllowedExternalIPGroups: []string{"*"}, AllowedServicePorts: all, AllowedExternalPorts: all}}, ExternalIPGroups: []api.ExternalIPGroup{{Name: "public", Family: "IPv4", Addresses: []api.Name{"203.0.113.10"}}}}, Status: api.NATGatewayStatus{ExternalIPGroups: []api.GroupIdentity{{Name: "public", GroupID: "1"}}}},
		Service: &core.Service{ObjectMeta: meta.ObjectMeta{UID: "s"}, Spec: core.ServiceSpec{Type: "LoadBalancer", Ports: []core.ServicePort{{Port: 443, Protocol: "TCP", NodePort: 30000, TargetPort: intstr.FromInt(5000)}}}, Status: core.ServiceStatus{LoadBalancer: core.LoadBalancerStatus{Ingress: []core.LoadBalancerIngress{{IP: "192.0.2.1"}}}}}}
}
func TestResolve(t *testing.T) {
	r := fixture()
	r.Resolve()
	a := r.Choices[0].Options[0]
	id := a.Mapping.MappingID
	if a.Mapping.TargetPort != 443 || a.Mapping.ExternalPort != 8443 {
		t.Fatal("wrong ports")
	}
	g := &r.App.Spec.Mappings[0]
	g.Name = "renamed"
	v := intstr.FromString("443")
	g.ServicePorts = &v
	r.Resolve()
	if r.Choices[0].Options[0].Mapping.MappingID != id {
		t.Fatal("unstable")
	}
	err := "error"
	lb := &r.Service.Status.LoadBalancer
	lb.Ingress[0].Ports = []core.PortStatus{{Port: 443, Protocol: "TCP", Error: &err}}
	lb.Ingress = append(lb.Ingress, core.LoadBalancerIngress{IP: "192.0.2.2"})
	r.Resolve()
	c := r.Choices[0]
	d := map[string]string{id: "Allow"}
	if _, s := c.Select(d); s != "Unknown" {
		t.Fatal(s)
	}
	other := c.Options[1].Mapping.MappingID
	d[other] = "Allow"
	if _, s := c.Select(d); s != "AmbiguousVIP" {
		t.Fatal(s)
	}
	d[other] = "Deny"
	if _, s := c.Select(d); s != "PortError" {
		t.Fatal(s)
	}
	lb.Ingress[0].Ports = nil
	r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{"192.0.2.1/32"}
	r.Resolve()
	if len(r.Choices[0].Options) != 1 {
		t.Fatal("authorization")
	}
	if _, s := r.Choices[0].Select(d); s != "" {
		t.Fatal(s)
	}
	r.Service.UID = "new"
	r.Resolve()
	if r.Choices[0].Options[0].Mapping.MappingID == id {
		t.Fatal("replacement")
	}
	g.ServicePorts = nil
	r.Service.Spec.Ports = append(r.Service.Spec.Ports, core.ServicePort{Port: 80, Protocol: "TCP"})
	r.Resolve()
	if r.Choices[0].Reason != "AmbiguousPort" {
		t.Fatal("inference")
	}
}

func TestDefaultAndExplicitGroup(t *testing.T) {
	r := fixture()
	r.Resolve()
	a := r.Choices[0].Options[0]
	s := r.Gateway
	s.Spec.ExternalIPGroups = append(s.Spec.ExternalIPGroups, api.ExternalIPGroup{Name: "second", Family: "IPv4", Default: true, Addresses: []api.Name{"203.0.113.11"}})
	s.Status.ExternalIPGroups = append(s.Status.ExternalIPGroups, api.GroupIdentity{Name: "second", GroupID: "2"})
	r.Resolve()
	if r.Choices[0].Options[0].Mapping.MappingID == a.Mapping.MappingID {
		t.Fatal("default")
	}
	key := api.GroupName("public")
	r.App.Spec.Mappings[0].ExternalIPGroupRefs = &api.GroupRefs{IPv4: &key}
	r.Resolve()
	if r.Choices[0].Options[0].Mapping.MappingID != a.Mapping.MappingID {
		t.Fatal("explicit")
	}
	key = "missing"
	r.Resolve()
	if r.Choices[0].Reason != "WaitingGroup" {
		t.Fatal("fallback")
	}
}
func TestBoundBeforeExpansion(t *testing.T) {
	r := fixture()
	g := &r.App.Spec.Mappings[0]
	g.Protocols = make([]api.Protocol, 10000)
	g.IPs = make([]api.Name, 10000)
	r.Resolve()
	if !r.OverLimit || len(r.Choices) != 0 {
		t.Fatal("unbounded")
	}
}
func TestVIPBudget(t *testing.T) {
	r := fixture()
	g := r.App.Spec.Mappings[0]
	for range 255 {
		r.App.Spec.Mappings = append(r.App.Spec.Mappings, g)
	}
	for i := 2; i < 20; i++ {
		r.Service.Status.LoadBalancer.Ingress = append(r.Service.Status.LoadBalancer.Ingress, core.LoadBalancerIngress{IP: fmt.Sprintf("192.0.2.%d", i)})
	}
	r.Resolve()
	if !r.OverLimit || len(r.Choices) != 0 {
		t.Fatal("partial expansion")
	}
	for _, cidr := range []api.Name{"192.0.2.1/32", "198.51.100.0/24"} {
		r.Gateway.Spec.Policies[0].AllowedVIPCIDRs = []api.Name{cidr}
		s := Request{App: r.App, Service: r.Service, Gateway: r.Gateway, Policy: r.Policy}
		s.Resolve()
		if s.OverLimit || len(s.Choices) != 256 {
			t.Fatal("unauthorized candidates consumed budget")
		}
		for _, choice := range s.Choices {
			if cidr == "192.0.2.1/32" && len(choice.Options) != 1 || cidr != "192.0.2.1/32" && choice.Reason != "Denied" {
				t.Fatal("wrong selection")
			}
		}
	}
}
