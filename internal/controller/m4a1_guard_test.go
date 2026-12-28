//go:build integration && (m4a1 || m4a2)

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	pairVIP     = "10.92.0.40"
	pairPort    = 56301
	pairNS      = "lb-test"
	pairService = "dual"
)

// Accept only the single, embedded client certificate from a disposable K3s
// kubeconfig. Never resolve paths, run plugins, use proxies or load defaults.
func pairConfig(data []byte) *rest.Config {
	raw, err := clientcmd.Load(data)
	if err != nil || len(raw.Contexts) != 1 || len(raw.Clusters) != 1 || len(raw.AuthInfos) != 1 {
		return nil
	}
	ctx := raw.Contexts[raw.CurrentContext]
	if ctx == nil {
		return nil
	}
	c, u := raw.Clusters[ctx.Cluster], raw.AuthInfos[ctx.AuthInfo]
	if c == nil || u == nil || c.Server != "https://127.0.0.1:6443" || c.InsecureSkipTLSVerify || c.ProxyURL != "" || c.TLSServerName != "" ||
		len(c.CertificateAuthorityData) == 0 || len(u.ClientCertificateData) == 0 || len(u.ClientKeyData) == 0 ||
		u.Exec != nil || u.AuthProvider != nil || u.Impersonate != "" {
		return nil
	}
	return &rest.Config{Host: c.Server, QPS: 100, Burst: 200,
		Proxy:           http.ProxyURL(nil),
		TLSClientConfig: rest.TLSClientConfig{CAData: c.CertificateAuthorityData, CertData: u.ClientCertificateData, KeyData: u.ClientKeyData}}
}

func pairServiceReady(s *core.Service) bool {
	ips := s.Status.LoadBalancer.Ingress
	return len(ips) == 1 && ips[0].IP == pairVIP && labServiceReady(s)
}

func labServiceReady(s *core.Service) bool {
	if s.Namespace != pairNS || s.Name != pairService || s.UID == "" || s.DeletionTimestamp != nil ||
		s.Spec.Type != core.ServiceTypeLoadBalancer || s.Spec.LoadBalancerClass == nil || *s.Spec.LoadBalancerClass != fixtureLBClass ||
		s.Spec.ExternalTrafficPolicy != core.ServiceExternalTrafficPolicyLocal || len(s.Spec.Ports) != 2 {
		return false
	}
	for _, ip := range s.Status.LoadBalancer.Ingress {
		for _, p := range ip.Ports {
			if p.Error != nil && *p.Error != "" {
				return false
			}
		}
	}
	var tcp, udp bool
	for _, p := range s.Spec.Ports {
		if p.Port != pairPort {
			return false
		}
		tcp = tcp || p.Protocol == core.ProtocolTCP
		udp = udp || p.Protocol == core.ProtocolUDP
	}
	return tcp && udp
}

func TestPairGuards(t *testing.T) {
	const sample = `apiVersion: v1
kind: Config
current-context: lab
contexts:
- name: lab
  context: {cluster: lab, user: lab}
clusters:
- name: lab
  cluster:
    certificate-authority-data: YQ==
    server: https://127.0.0.1:6443
users:
- name: lab
  user:
    client-certificate-data: Yg==
    client-key-data: Yw==
`
	if pairConfig([]byte(sample)) == nil || pairConfig([]byte(sample+"    exec: {command: ignore}\n")) != nil ||
		pairConfig([]byte(strings.ReplaceAll(sample, "127.0.0.1", "192.0.2.1"))) != nil || pairConfig(nil) != nil {
		t.Fatal("kubeconfig guard")
	}
	s := new(core.Service)
	s.Name, s.Namespace, s.UID = pairService, pairNS, "one"
	class := fixtureLBClass
	s.Spec = core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, LoadBalancerClass: &class, ExternalTrafficPolicy: core.ServiceExternalTrafficPolicyLocal,
		Ports: []core.ServicePort{{Port: pairPort, Protocol: "TCP"}, {Port: pairPort, Protocol: "UDP"}}}
	s.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: pairVIP}}
	if !pairServiceReady(s) {
		t.Fatal("pair rejected")
	}
	s.Status.LoadBalancer.Ingress[0].IP = "10.90.0.40"
	if pairServiceReady(s) {
		t.Fatal("resident VIP accepted")
	}
	s.Status.LoadBalancer.Ingress[0].IP = pairVIP
	s.Spec.Ports[1].Protocol = "TCP"
	if pairServiceReady(s) {
		t.Fatal("missing UDP accepted")
	}
}

func TestPairVersions(t *testing.T) {
	old := pairEndpoint{id: "id", version: "9", endpoint: "99"}
	old.claim.UID = "one"
	next := pairEndpoint{id: "id", version: "10", endpoint: "100"}
	next.claim.UID = "two"
	if !old.recreated(next) {
		t.Fatal("decimal version ordering")
	}
	next.endpoint = "99"
	if old.recreated(next) {
		t.Fatal("endpoint version reused")
	}
	next.endpoint, next.version = "100", "8"
	if old.recreated(next) {
		t.Fatal("logical version regressed")
	}
}

// Reach the actual client-go PUT path against envtest. No real gateway is used.
func TestPairReleaseEvidence(t *testing.T) {
	ctx := t.Context()
	cfg, c := localAPIAt(t, "", true)
	e := &Engine{Store: &Store{Reader: c, Writer: c, Namespace: "default"}}
	_, q, v := existingMapping()
	v.Owner.Class = fixtureLBClass
	v.Mapping.Protocol = "UDP"
	m, err := mapping.Identify(v.Owner, v.Mapping)
	must(t, err)
	v.Mapping, v.Reservation, v.Generation, v.Policy = m, "Cooperative", 1, "policy"
	v.Service = client.ObjectKeyFromObject(q.Service)
	v.Requester, v.RequestID, v.Intent = fixtureController, "reserve-1", "Reserve"
	x := &VIPReservationClaim{ObjectMeta: meta.ObjectMeta{Name: endpointName(v.Candidate), Finalizers: []string{finalizer}, Annotations: map[string]string{unstarted: "v1"}}, Spec: v.claimSpec()}
	must(t, c.Create(ctx, x))
	v.ReservationUID, v.ReservationGeneration, v.RequestGeneration = string(x.UID), x.Generation, x.Generation
	v.Cleaning, v.Withdrawn = true, true
	v.Op = &operation{Kind: "Delete", Expected: "3", Term: "term", Round: "1", ID: "delete"}
	r := newRecord("default", q.App, q.Gateway)
	must(t, e.persist(ctx, r))
	r.UID = string(r.secret.UID)
	r.Entries[m.MappingID] = v
	rev, no := "4", false
	o := gateway.Observation{Header: gateway.Header{APIVersion: "v1", Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true}, Protection: gateway.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no}}
	for _, tc := range []string{"pending", "missing coverage", "clean"} {
		v.Op.Pending = tc == "pending"
		o.Coverage.Runtime = tc != "missing coverage"
		must(t, e.persist(ctx, r))
		w := releaseWitness{reader: c, failed: make(chan struct{}), observe: func(context.Context) (gateway.Observation, error) { return o, nil }}
		w.expect(pairEndpoint{id: m.MappingID, base: v.Base, version: v.Version, claim: *x, secret: client.ObjectKeyFromObject(r.secret), journalUID: r.UID})
		config := rest.CopyConfig(cfg)
		config.Wrap(w.wrap)
		cl, err := client.New(config, client.Options{Scheme: c.Scheme()})
		must(t, err)
		next := x.DeepCopy()
		next.Spec.Intent, next.Spec.RequestID = "Release", "release-2"
		err = cl.Update(ctx, next, client.DryRunAll)
		if tc == "clean" {
			must(t, err)
			if w.proof(next) != rev {
				t.Fatal("missing evidence")
			}
		} else if err == nil || w.proof(next) != "" {
			t.Fatal("unsafe release", tc)
		}
	}
}
func TestPairUnsubmittedReleaseEvidence(t *testing.T) {
	ctx := t.Context()
	e, _, a, db, p, _ := fixture(t, "Cooperative")
	x, err := e.lookupClaim(ctx, p.Candidate)
	must(t, err)
	x.Status = VIPReservationClaimStatus{Result: "Invalidated", RequestID: x.Spec.RequestID, ObservedGeneration: x.Generation}
	must(t, fixtureAdmin(e).Status().Update(ctx, x))
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	v.invalidateReservation()
	v.withdraw(gateway.Observation{}, false)
	must(t, e.persist(ctx, r))
	old := pairEndpoint{id: p.Mapping.MappingID, claim: *x, secret: client.ObjectKeyFromObject(r.secret), journalUID: r.UID, unsubmittedRevision: "4"}
	next := x.DeepCopy()
	next.Spec.Intent, next.Spec.RequestID = "Release", "release-2"
	next.Annotations[releaseKey] = string(x.UID) + "/" + x.Spec.RequestID + "/" + next.Spec.RequestID
	rev, no := "4", false
	o := gateway.Observation{Header: gateway.Header{Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true}, Protection: gateway.Protection{Complete: true, EmergencyDisabled: &no, Retiring: &no}}
	check := func(label string, want bool) {
		t.Helper()
		w := releaseWitness{reader: e.Reader, failed: make(chan struct{}), observe: func(context.Context) (gateway.Observation, error) { return o, nil }}
		w.expect(old)
		body, err := json.Marshal(next)
		must(t, err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, "/", bytes.NewReader(body))
		must(t, err)
		if w.verify(req) != want || (w.proof(next) == rev) != want {
			t.Fatal(label)
		}
	}
	check("still wanted", false)
	must(t, e.Client.Delete(ctx, a))
	o.Coverage.Runtime = false
	check("incomplete coverage", false)
	o.Coverage.Runtime = true
	rev = "5"
	check("revision advanced despite empty device", false)
	rev = "4"
	check("cancelled", true)
	next.Annotations[releaseKey] = string(x.UID) + "/wrong/" + next.Spec.RequestID
	check("wrong Reserve request", false)
}
