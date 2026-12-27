//go:build integration && m2 && linux

package controller

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type endpointM2 struct {
	service     *core.Service
	app         *api.NATMapping
	vip, banner string
}

func (l *labM2) apply(name, vip, banner string) endpointM2 {
	svc := &core.Service{ObjectMeta: labObject(name), Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Ports: []core.ServicePort{{Port: 443}}}}
	l.create(svc)
	svc.Status.LoadBalancer.Ingress = []core.LoadBalancerIngress{{IP: vip}}
	must(l.T, l.k.Status().Update(l.ctx, svc))
	port := intstr.FromInt(8443)
	app := &api.NATMapping{ObjectMeta: labObject(name), Spec: api.NATMappingSpec{Gateway: "edge", ServiceRef: api.ServiceReference{Name: api.Name(name)}, Mappings: []api.MappingGroup{{ExternalPorts: &port}}}}
	l.create(app)
	return endpointM2{svc, app, vip, banner}
}

func (l *labM2) refresh(x endpointM2) {
	l.Helper()
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(x.app), x.app))
}

func (l *labM2) record(x endpointM2) *record {
	l.Helper()
	var s core.Secret
	must(l.T, l.k.Get(l.ctx, client.ObjectKey{Namespace: "default", Name: prefix + string(x.app.UID)}, &s))
	r, err := decode(&s)
	must(l.T, err)
	return r
}

// Read the actual Kubernetes watch history, even when a pending operation
// has already been replaced by its receipt by the time status becomes True.
func (l *labM2) registered(x endpointM2, id string, final *operation) {
	l.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-l.events.ResultChan():
			s, isSecret := ev.Object.(*core.Secret)
			if !ok || !isSecret {
				l.Fatal("lost mapping journal watch")
			}
			if s.Name != prefix+string(x.app.UID) || s.DeletionTimestamp != nil {
				continue
			}
			r, err := decode(s)
			must(l.T, err)
			v := r.Entries[id]
			if v == nil || v.Op == nil || v.Op.ID != final.ID {
				continue
			}
			if !started(x.app, r) || !v.Op.Pending || v.Op.Outcome != "" || v.Op.Kind != "Create" || v.Owner.ServiceUID != string(x.service.UID) || v.Reservation != "Independent" || v.Mapping.TargetAddress != x.vip || v.Op.Expected != final.Expected {
				l.Fatal("missing durable pre-write registration")
			}
			return
		case <-timeout:
			l.Fatal("no pre-write journal event")
		}
	}
}

func (l *labM2) verified(x endpointM2) {
	l.Helper()
	defer func() {
		if l.Failed() {
			l.Log("status", x.app.Status.Reason, x.app.Status.Eligible, len(x.app.Status.Mappings), x.app.Status.Decisions)
		}
	}()
	l.wait("verified "+x.banner, func() bool {
		l.refresh(x)
		if len(x.app.Status.Mappings) != 1 || len(x.app.Status.Mappings[0].Endpoints) != 1 {
			return false
		}
		ep := x.app.Status.Mappings[0].Endpoints[0]
		return ep.Eligible == "True" && ep.ConfigSynced == "True" && ep.Applied == "True" && ep.RuntimeVerified == "True"
	})
	m := x.app.Status.Mappings[0]
	ep := m.Endpoints[0]
	r := l.record(x)
	v := r.Entries[m.MappingID]
	if !started(x.app, r) || v == nil || v.Op == nil || v.Op.Pending || v.Op.Outcome != "Accepted" || v.risky() || v.Version != m.MappingVersion || m.TargetAddress != x.vip || m.Protocol != "TCP" || m.TargetPort != 443 || m.ExternalPort != 8443 || ep.Address != wan {
		l.Fatal("unexpected accepted mapping")
	}
	l.registered(x, m.MappingID, v.Op)
	o := readLab(l, l.device.Observe)
	if !clearView(o) || !gatewayProtectionActive(o.Protection) || len(o.Mappings) != 1 || len(o.Mappings[0].Endpoints) != 1 {
		l.Fatal("unexpected device view")
	}
	d := o.Mappings[0]
	device := d.Endpoints[0]
	checked, err := time.Parse(time.RFC3339Nano, ep.LastCheckedAt)
	must(l.T, err)
	want := v.Mapping
	want.Metadata, d.Mapping.Metadata = nil, nil
	if d.Mapping != want || d.Phase != "Active" || d.BaseRevision != v.Base || d.MappingVersion != m.MappingVersion ||
		device.Address != wan || device.EndpointVersion != ep.EndpointVersion || device.Commit.Result != "Succeeded" ||
		device.Runtime.Result != "Match" || device.Commit.AppliedAt == nil || stamp(*device.Commit.AppliedAt) != ep.LastAppliedAt ||
		device.Runtime.CheckedAt == nil || checked.Before(*device.Commit.AppliedAt) || checked.After(*device.Runtime.CheckedAt) {
		l.Fatal("device evidence differs from controller status")
	}
	sum := sha256.Sum256([]byte(m.MappingID + ":" + wan + ":" + ep.EndpointVersion))
	l.tag = fmt.Sprintf("enat_%x", sum[:8])
	l.Log("verified", x.banner, "version", m.MappingVersion, "applied", ep.LastAppliedAt, "checked", ep.LastCheckedAt)
	l.pf(x.vip)
	l.traffic(x.banner)
}

func (l *labM2) pf(vip string) {
	l.Helper()
	cmd := "rules"
	if vip == "" {
		cmd = "empty"
	}
	out, err := exec.CommandContext(l.ctx, "/lab/pf-console", cmd).Output()
	must(l.T, err)
	if vip == "" {
		if strings.TrimSpace(string(out)) != `{"emptyVerified":true,"anchorRisk":false}` {
			l.Fatal("anchor not empty")
		}
		return
	}
	want := fmt.Sprintf("rdr on vtnet1 inet proto tcp from any to %s port = 8443 tag %s -> %s port 443\n"+
		"pass in quick on vtnet1 inet proto tcp from any to %s port = 443 flags S/SA keep state label %q tagged %s", wan, l.tag, vip, vip, l.tag, l.tag)
	if l.tag == "" || strings.TrimSpace(string(out)) != want {
		l.Fatal("unexpected PF rule pair")
	}
	dialM2(l.T, vip+":443", "")
}

func (l *labM2) traffic(banner string) {
	l.Helper()
	dialM2(l.T, wan+":8443", banner)
	dialM2(l.T, wan+":8444", "")
}
func dialM2(t *testing.T, addr, want string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", addr, 1500*time.Millisecond)
	if err != nil {
		if want == "" && (errors.Is(err, syscall.ECONNREFUSED) || os.IsTimeout(err)) {
			return
		}
		t.Fatal(err)
	}
	defer conn.Close()
	if want == "" {
		t.Fatal("unexpected open port", addr)
	}
	must(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	got, err := io.ReadAll(io.LimitReader(conn, 8))
	must(t, err)
	if string(got) != want+"\n" {
		t.Fatal("wrong backend")
	}
}

func (l *labM2) gone(o client.Object) {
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
func (l *labM2) withdraw(x endpointM2) {
	l.Helper()
	must(l.T, l.k.Delete(l.ctx, x.app))
	l.gone(x.app)
	l.gone(&core.Secret{ObjectMeta: labObject(prefix + string(x.app.UID))})
}
func (l *labM2) forward(stage string, restart func()) {
	l.pf("")
	l.traffic("")
	dialM2(l.T, vipA+":443", "")
	dialM2(l.T, vipB+":443", "")
	x := l.apply("a", vipA, "A")
	l.verified(x)
	if stage == "handoff" || stage == "full" {
		x = l.compete(x)
	}
	if stage == "full" || stage == "recovery" {
		x = l.serviceFirst(x, restart)
	}
	l.withdraw(x)
	l.empty()
	l.pf("")
	l.traffic("")
}
