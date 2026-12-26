//go:build integration && m2 && linux

package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Only remove the lab's public trust anchor. The independent observer and
// WAN remain usable while the controller cannot establish its connection.
func (l *labM2) serviceFirst(x endpointM2) endpointM2 {
	id := x.app.Status.Mappings[0].MappingID
	old := l.record(x)
	ca := &core.ConfigMap{ObjectMeta: labObject("m2-ca")}
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(l.T, l.k.Delete(l.ctx, ca))
	restored := false
	restore := func() {
		if !restored {
			l.create(&core.ConfigMap{ObjectMeta: labObject("m2-ca"), Data: ca.Data})
			restored = true
		}
	}
	defer restore()
	l.wait("management unavailable", func() bool {
		var g api.NATGateway
		must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: "edge"}, &g))
		return g.Status.Reason == "ConnectionInvalid" && g.Status.PendingRound == ""
	})
	must(l.T, l.k.Delete(l.ctx, x.service))
	l.gone(x.service)
	l.wait("retained old service responsibility", func() bool {
		l.refresh(x)
		v := l.record(x).Entries[id]
		return v != nil && v.Cleaning && !v.Withdrawn && x.app.Status.Reason == "WaitingService"
	})
	must(l.T, l.k.Delete(l.ctx, x.app))
	y := l.apply("again", vipA, "A")
	l.wait("replacement evaluated", func() bool {
		l.refresh(y)
		return y.app.Status.ObservedGeneration == y.app.Generation && len(y.app.Status.Decisions) == 1 && y.app.Status.Decisions[0].Eligible != "True"
	})
	l.refresh(x)
	r := l.record(x)
	v := r.Entries[id]
	if x.app.DeletionTimestamp == nil || !protectedObject(x.app) || r.UID != old.UID || v == nil || v.Withdrawn || !v.Cleaning || v.Owner.ServiceUID != string(x.service.UID) || v.Mapping.TargetAddress != x.vip || v.Mapping.TargetPort != 443 || v.Reservation != "Independent" || y.app.Status.Eligible == "True" {
		l.Fatal("lost old responsibility or enabled replacement before cleanup")
	}
	l.pf(x.vip)
	l.traffic(x.banner)
	l.Log("M2.5 Service removed first, retained finalizer and original VIP, replacement blocked")
	restore()
	l.gone(x.app)
	l.gone(&core.Secret{ObjectMeta: labObject(prefix + string(x.app.UID))})
	l.successor(x, y)
	return y
}
