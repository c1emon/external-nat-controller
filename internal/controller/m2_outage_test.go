//go:build integration && m2 && linux

package controller

import (
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Only remove the lab's public trust anchor. The independent observer and
// WAN remain usable while the controller cannot establish its connection.
func (l *labM2) serviceFirst(x endpointM2, restart func()) endpointM2 {
	id := x.app.Status.Mappings[0].MappingID
	old := l.record(x.app)
	ca := &core.ConfigMap{ObjectMeta: labObject("m2-ca")}
	must(l.T, l.k.Get(l.ctx, client.ObjectKeyFromObject(ca), ca))
	must(l.T, l.k.Delete(l.ctx, ca))
	// Never re-enable a blocked successor from a deferred failure path.
	l.wait("management unavailable", func() bool {
		var g api.NATGateway
		must(l.T, l.k.Get(l.ctx, client.ObjectKey{Name: "edge"}, &g))
		return g.Status.Reason == "ConnectionInvalid" && g.Status.PendingRound == ""
	})
	must(l.T, l.k.Delete(l.ctx, x.service))
	l.gone(x.service)
	l.wait("retained old service responsibility", func() bool {
		l.refresh(x)
		v := l.record(x.app).Entries[id]
		return v != nil && v.Cleaning && !v.Withdrawn && x.app.Status.Reason == "WaitingService" && x.app.Status.Eligible == "False"
	})
	must(l.T, l.k.Delete(l.ctx, x.app))
	// Create the rival only after the new manager starts. Its Conflict
	// must be a new decision, not status cached from the previous term.
	if restart != nil {
		restart()
	}
	vip, banner := vipA, "A"
	if x.vip == vipA {
		vip, banner = vipB, "B"
	}
	y := l.apply("again", vip, banner)
	l.conflict(y)
	l.refresh(x)
	r := l.record(x.app)
	v := r.Entries[id]
	if x.app.DeletionTimestamp == nil || !hasNATFinalizer(x.app) || r.UID != old.UID || v == nil || v.Withdrawn || !v.Cleaning || v.Owner.ServiceUID != string(x.service.UID) || v.Mapping.TargetAddress != x.vip || v.Mapping.TargetPort != 443 || v.Reservation != "Independent" || y.app.Status.Eligible == "True" {
		l.Fatal("lost old responsibility or enabled replacement before cleanup")
	}
	l.pf(x.vip)
	l.traffic(x.banner)
	if restart != nil {
		l.Log("M3.2 manager restarted offline, new rival blocked, original PF and TCP target retained")
	} else {
		l.Log("M2.5 Service removed first, retained finalizer and original VIP, replacement blocked")
	}
	l.create(&core.ConfigMap{ObjectMeta: labObject("m2-ca"), Data: ca.Data})
	l.gone(x.app)
	l.gone(&core.Secret{ObjectMeta: labObject(prefix + string(x.app.UID))})
	l.successor(x, y, id)
	return y
}
